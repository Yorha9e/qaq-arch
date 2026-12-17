package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/config"
	"github.com/Yorha9e/qaq-arch/internal/store"
)

type doctorFixture struct {
	configPath   string
	databasePath string
	database     *store.DB
	profileDir   string
}

type doctorTLSMaterial struct {
	config  config.TLSConfig
	caPEM   []byte
	certPEM map[string][]byte
	keyPEM  map[string][]byte
}

func TestDoctorValid(t *testing.T) {
	for _, mode := range []string{"insecure_dev", "local_cert", "mtls"} {
		t.Run(mode, func(t *testing.T) {
			fixture := newDoctorFixture(t)
			if mode == "insecure_dev" {
				missing := filepath.Join(t.TempDir(), "missing")
				writeDoctorTLSConfig(t, fixture.configPath, mode, config.TLSConfig{
					CAFile:            missing + "-ca.pem",
					QaqdCertFile:      missing + "-qaqd-cert.pem",
					QaqdKeyFile:       missing + "-qaqd-key.pem",
					QaqWorkerCertFile: missing + "-worker-cert.pem",
					QaqWorkerKeyFile:  missing + "-worker-key.pem",
					QaqIndexCertFile:  missing + "-index-cert.pem",
					QaqIndexKeyFile:   missing + "-index-key.pem",
					ServerName:        "localhost",
				})
			} else {
				material := newDoctorTLSMaterial(t, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
				writeDoctorTLSConfig(t, fixture.configPath, mode, material.config)
			}

			before, err := os.ReadFile(fixture.databasePath)
			if err != nil {
				t.Fatalf("read database before doctor: %v", err)
			}
			report, err := runDoctor(context.Background(), fixture.configPath)
			if err != nil {
				t.Fatalf("doctor valid error: %v", err)
			}
			if !report.OK {
				t.Fatalf("doctor report = %+v, want success", report)
			}
			wantNames := []string{"config", "knowledge_profile"}
			if mode != "insecure_dev" {
				wantNames = append(wantNames, "tls_material")
			}
			wantNames = append(wantNames, "sqlite_ro", "qaq_ops_chain", "worker_tcp", "index_tcp")
			if len(report.Checks) != len(wantNames) {
				t.Fatalf("doctor checks = %+v, want names %v", report.Checks, wantNames)
			}
			for index, name := range wantNames {
				if report.Checks[index].Name != name || !report.Checks[index].Passed {
					t.Fatalf("doctor check %d = %+v, want %s passing", index, report.Checks[index], name)
				}
			}
			after, err := os.ReadFile(fixture.databasePath)
			if err != nil {
				t.Fatalf("read database after doctor: %v", err)
			}
			if !bytes.Equal(before, after) {
				t.Fatal("doctor modified the SQLite database file")
			}
		})
	}
}

func TestDoctorKnowledgeProfileFailure(t *testing.T) {
	tests := []struct {
		name    string
		prepare func(t *testing.T, fixture *doctorFixture)
		want    string
	}{
		{
			name: "missing profile directory",
			prepare: func(t *testing.T, fixture *doctorFixture) {
				setDoctorProfileDir(t, fixture, filepath.Join(t.TempDir(), "missing-profiles"))
			},
			want: "read profile directory",
		},
		{
			name: "invalid profile",
			prepare: func(t *testing.T, fixture *doctorFixture) {
				if err := os.WriteFile(filepath.Join(fixture.profileDir, "engineering_v1.toml"), []byte("schema_version = \"1\"\nprofile_id =\n"), 0o600); err != nil {
					t.Fatalf("write invalid profile: %v", err)
				}
			},
			want: "kprofile",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fixture := newDoctorFixture(t)
			test.prepare(t, fixture)
			report, err := runDoctor(context.Background(), fixture.configPath)
			requireDoctorErrorCode(t, err, apierr.CodeInternal)
			if report.OK {
				t.Fatalf("doctor report = %+v, want failure", report)
			}
			check := requireDoctorCheck(t, report, "knowledge_profile", false)
			if !strings.Contains(check.Detail, test.want) {
				t.Fatalf("knowledge_profile detail = %q, want substring %q", check.Detail, test.want)
			}
			requireDoctorCheck(t, report, "config", true)
			requireDoctorCheck(t, report, "sqlite_ro", true)
			requireDoctorCheck(t, report, "qaq_ops_chain", true)
			requireDoctorCheck(t, report, "worker_tcp", true)
			requireDoctorCheck(t, report, "index_tcp", true)
		})
	}
}

func TestDoctorTLSMaterialFailure(t *testing.T) {
	tests := []struct {
		name    string
		prepare func(t *testing.T, material *doctorTLSMaterial)
		want    string
	}{
		{
			name: "missing CA",
			prepare: func(t *testing.T, material *doctorTLSMaterial) {
				removeDoctorFile(t, material.config.CAFile)
			},
			want: "read CA certificate",
		},
		{
			name: "invalid CA",
			prepare: func(t *testing.T, material *doctorTLSMaterial) {
				writeDoctorFile(t, material.config.CAFile, []byte("not a PEM certificate"))
			},
			want: "parse CA certificate",
		},
		{
			name: "missing qaqd certificate",
			prepare: func(t *testing.T, material *doctorTLSMaterial) {
				removeDoctorFile(t, material.config.QaqdCertFile)
			},
			want: "load qaqd certificate/key pair",
		},
		{
			name: "missing qaqd key",
			prepare: func(t *testing.T, material *doctorTLSMaterial) {
				removeDoctorFile(t, material.config.QaqdKeyFile)
			},
			want: "load qaqd certificate/key pair",
		},
		{
			name: "missing qaq-worker certificate",
			prepare: func(t *testing.T, material *doctorTLSMaterial) {
				removeDoctorFile(t, material.config.QaqWorkerCertFile)
			},
			want: "load qaq-worker certificate/key pair",
		},
		{
			name: "missing qaq-worker key",
			prepare: func(t *testing.T, material *doctorTLSMaterial) {
				removeDoctorFile(t, material.config.QaqWorkerKeyFile)
			},
			want: "load qaq-worker certificate/key pair",
		},
		{
			name: "missing qaq-index certificate",
			prepare: func(t *testing.T, material *doctorTLSMaterial) {
				removeDoctorFile(t, material.config.QaqIndexCertFile)
			},
			want: "load qaq-index certificate/key pair",
		},
		{
			name: "missing qaq-index key",
			prepare: func(t *testing.T, material *doctorTLSMaterial) {
				removeDoctorFile(t, material.config.QaqIndexKeyFile)
			},
			want: "load qaq-index certificate/key pair",
		},
		{
			name: "invalid qaqd key",
			prepare: func(t *testing.T, material *doctorTLSMaterial) {
				writeDoctorFile(t, material.config.QaqdKeyFile, []byte("PRIVATE-KEY-CONTENT-MUST-NOT-LEAK"))
			},
			want: "load qaqd certificate/key pair",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fixture := newDoctorFixture(t)
			material := newDoctorTLSMaterial(t, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
			writeDoctorTLSConfig(t, fixture.configPath, "local_cert", material.config)
			test.prepare(t, &material)

			report, err := runDoctor(context.Background(), fixture.configPath)
			requireDoctorErrorCode(t, err, apierr.CodeInternal)
			if report.OK {
				t.Fatalf("doctor report = %+v, want failure", report)
			}
			check := requireDoctorCheck(t, report, "tls_material", false)
			if !strings.Contains(check.Detail, test.want) {
				t.Fatalf("tls_material detail = %q, want substring %q", check.Detail, test.want)
			}
			requireDoctorCheck(t, report, "config", true)
			requireDoctorCheck(t, report, "knowledge_profile", true)
			requireDoctorCheck(t, report, "sqlite_ro", true)
			requireDoctorCheck(t, report, "qaq_ops_chain", true)
			requireDoctorCheck(t, report, "worker_tcp", true)
			requireDoctorCheck(t, report, "index_tcp", true)
		})
	}
}

func TestDoctorTLSRejectsInvalidValidity(t *testing.T) {
	tests := []struct {
		name       string
		notBefore  time.Time
		notAfter   time.Time
		wantDetail string
	}{
		{
			name:       "expired certificate",
			notBefore:  time.Now().Add(-2 * time.Hour),
			notAfter:   time.Now().Add(-time.Hour),
			wantDetail: "expired",
		},
		{
			name:       "not yet valid certificate",
			notBefore:  time.Now().Add(time.Hour),
			notAfter:   time.Now().Add(2 * time.Hour),
			wantDetail: "not valid before",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fixture := newDoctorFixture(t)
			material := newDoctorTLSMaterial(t, test.notBefore, test.notAfter)
			writeDoctorTLSConfig(t, fixture.configPath, "mtls", material.config)

			report, err := runDoctor(context.Background(), fixture.configPath)
			requireDoctorErrorCode(t, err, apierr.CodeInternal)
			if report.OK {
				t.Fatalf("doctor report = %+v, want failure", report)
			}
			check := requireDoctorCheck(t, report, "tls_material", false)
			if !strings.Contains(check.Detail, test.wantDetail) {
				t.Fatalf("tls_material detail = %q, want substring %q", check.Detail, test.wantDetail)
			}
			requireDoctorCheck(t, report, "config", true)
			requireDoctorCheck(t, report, "knowledge_profile", true)
			requireDoctorCheck(t, report, "sqlite_ro", true)
			requireDoctorCheck(t, report, "qaq_ops_chain", true)
			requireDoctorCheck(t, report, "worker_tcp", true)
			requireDoctorCheck(t, report, "index_tcp", true)
		})
	}
}

func TestDoctorTLSFailuresDoNotExposePrivateMaterial(t *testing.T) {
	t.Run("invalid key content", func(t *testing.T) {
		fixture := newDoctorFixture(t)
		material := newDoctorTLSMaterial(t, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
		writeDoctorTLSConfig(t, fixture.configPath, "local_cert", material.config)
		const secret = "PRIVATE-KEY-CONTENT-MUST-NOT-LEAK"
		writeDoctorFile(t, material.config.QaqdKeyFile, []byte(secret))

		code, output := runDoctorOutput(t, fixture.configPath)
		if code == 0 {
			t.Fatalf("doctor output = %s, want non-zero exit", output)
		}
		if !strings.Contains(output, "tls_material") {
			t.Fatalf("doctor output = %s, want tls_material failure", output)
		}
		if strings.Contains(output, secret) {
			t.Fatalf("doctor output exposed private key content: %s", output)
		}
	})

	t.Run("expired certificate with valid private key", func(t *testing.T) {
		fixture := newDoctorFixture(t)
		material := newDoctorTLSMaterial(t, time.Now().Add(-2*time.Hour), time.Now().Add(-time.Hour))
		writeDoctorTLSConfig(t, fixture.configPath, "mtls", material.config)

		code, output := runDoctorOutput(t, fixture.configPath)
		if code == 0 {
			t.Fatalf("doctor output = %s, want non-zero exit", output)
		}
		if !strings.Contains(output, "expired") {
			t.Fatalf("doctor output = %s, want expired certificate failure", output)
		}
		block, _ := pem.Decode(material.keyPEM["qaqd"])
		if block == nil {
			t.Fatal("test private key is not PEM encoded")
		}
		if strings.Contains(output, "PRIVATE KEY") || strings.Contains(output, strings.TrimSpace(string(block.Bytes))) {
			t.Fatalf("doctor output exposed private key material: %s", output)
		}
	})
}

func TestDoctorQaqOpsChainFailure(t *testing.T) {
	fixture := newDoctorFixture(t)
	appendDoctorOpsEvent(t, fixture.database, "config.doctor_test")
	if _, err := fixture.database.RW().Exec(`UPDATE events SET payload=? WHERE tenant_id=? AND seq=?`, []byte("tampered"), store.OpsTenantID, 2); err != nil {
		t.Fatalf("tamper qaq-ops event: %v", err)
	}

	report, err := runDoctor(context.Background(), fixture.configPath)
	requireDoctorErrorCode(t, err, apierr.CodeInternal)
	if report.OK {
		t.Fatalf("doctor report = %+v, want failure", report)
	}
	check := requireDoctorCheck(t, report, "qaq_ops_chain", false)
	if !strings.Contains(check.Detail, "hash mismatch") {
		t.Fatalf("qaq_ops_chain detail = %q, want hash mismatch", check.Detail)
	}
	requireDoctorCheck(t, report, "config", true)
	requireDoctorCheck(t, report, "knowledge_profile", true)
	requireDoctorCheck(t, report, "sqlite_ro", true)
	requireDoctorCheck(t, report, "worker_tcp", true)
	requireDoctorCheck(t, report, "index_tcp", true)
}

func TestDoctorConfigFailureStopsChecks(t *testing.T) {
	report, err := runDoctor(context.Background(), filepath.Join(t.TempDir(), "missing.toml"))
	requireDoctorErrorCode(t, err, apierr.CodeValidationFailed)
	if report.OK {
		t.Fatalf("doctor report = %+v, want failure", report)
	}
	if len(report.Checks) != 1 {
		t.Fatalf("doctor checks = %+v, want only config", report.Checks)
	}
	requireDoctorCheck(t, report, "config", false)
}

func newDoctorFixture(t *testing.T) *doctorFixture {
	t.Helper()
	databasePath, database := newTestDatabase(t)
	appendDoctorOpsEvent(t, database, "config.doctor_fixture")
	profileDir := t.TempDir()
	writeDoctorFile(t, filepath.Join(profileDir, "engineering_v1.toml"), []byte(`schema_version = "1"
profile_id = "engineering_v1"
profile_version = "1.0.0"
profile_kind = "governance"
description = "Doctor test knowledge profile."
`))
	workerTarget := listenDoctorTCP(t)
	indexTarget := listenDoctorTCP(t)
	configPath := writeTestConfig(t, databasePath, workerTarget, indexTarget)
	writeDoctorKnowledgeProfileConfig(t, configPath, profileDir)
	return &doctorFixture{
		configPath:   configPath,
		databasePath: databasePath,
		database:     database,
		profileDir:   profileDir,
	}
}

func appendDoctorOpsEvent(t *testing.T, database *store.DB, event string) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.WriteTx(ctx)
	if err != nil {
		t.Fatalf("WriteTx: %v", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := store.AppendOpsEventTx(ctx, tx, event, "doctor-test", "doctor-request", map[string]any{"source": "doctor_test"}); err != nil {
		t.Fatalf("AppendOpsEventTx: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit ops event: %v", err)
	}
}

func listenDoctorTCP(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for doctor TCP check: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	return listener.Addr().String()
}

func writeDoctorKnowledgeProfileConfig(t *testing.T, configPath, profileDir string) {
	t.Helper()
	content := string(readDoctorFile(t, configPath))
	section := fmt.Sprintf("[knowledge_profile]\nprofile_dir = %q\ndefault_profile = \"engineering_v1\"\ntenant_profiles = {}\nproject_profiles = {}\n\n", filepath.ToSlash(profileDir))
	content = strings.Replace(content, "[legacy_sync]", section+"[legacy_sync]", 1)
	writeDoctorFile(t, configPath, []byte(content))
}

func setDoctorProfileDir(t *testing.T, fixture *doctorFixture, profileDir string) {
	t.Helper()
	content := string(readDoctorFile(t, fixture.configPath))
	oldValue := fmt.Sprintf("profile_dir = %q", filepath.ToSlash(fixture.profileDir))
	newValue := fmt.Sprintf("profile_dir = %q", filepath.ToSlash(profileDir))
	if !strings.Contains(content, oldValue) {
		t.Fatal("doctor config is missing profile_dir")
	}
	writeDoctorFile(t, fixture.configPath, []byte(strings.Replace(content, oldValue, newValue, 1)))
}

func writeDoctorTLSConfig(t *testing.T, configPath, mode string, tlsConfig config.TLSConfig) {
	t.Helper()
	content := readDoctorFile(t, configPath)
	content = []byte(strings.Replace(string(content), `mode = "insecure_dev"`, fmt.Sprintf("mode = %q", mode), 1))
	section := fmt.Sprintf(`[tls]
ca_file = %q
qaqd_cert_file = %q
qaqd_key_file = %q
qaq_worker_cert_file = %q
qaq_worker_key_file = %q
qaq_index_cert_file = %q
qaq_index_key_file = %q
server_name = %q

`, filepath.ToSlash(tlsConfig.CAFile), filepath.ToSlash(tlsConfig.QaqdCertFile), filepath.ToSlash(tlsConfig.QaqdKeyFile), filepath.ToSlash(tlsConfig.QaqWorkerCertFile), filepath.ToSlash(tlsConfig.QaqWorkerKeyFile), filepath.ToSlash(tlsConfig.QaqIndexCertFile), filepath.ToSlash(tlsConfig.QaqIndexKeyFile), tlsConfig.ServerName)
	content = []byte(strings.Replace(string(content), "[services.qaqd]", section+"[services.qaqd]", 1))
	writeDoctorFile(t, configPath, content)
}

func newDoctorTLSMaterial(t *testing.T, leafNotBefore, leafNotAfter time.Time) doctorTLSMaterial {
	t.Helper()
	dir := t.TempDir()
	now := time.Now()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate CA key: %v", err)
	}
	caTemplate := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "doctor test CA"},
		NotBefore:             now.Add(-48 * time.Hour),
		NotAfter:              now.Add(48 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create CA certificate: %v", err)
	}
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
	caFile := filepath.Join(dir, "ca.pem")
	writeDoctorFile(t, caFile, caPEM)
	material := doctorTLSMaterial{
		config:  config.TLSConfig{CAFile: caFile, ServerName: "localhost"},
		caPEM:   caPEM,
		certPEM: make(map[string][]byte),
		keyPEM:  make(map[string][]byte),
	}
	for index, name := range []string{"qaqd", "qaq-worker", "qaq-index"} {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatalf("generate %s key: %v", name, err)
		}
		leafTemplate := &x509.Certificate{
			SerialNumber: big.NewInt(int64(index + 2)),
			Subject:      pkix.Name{CommonName: name},
			DNSNames:     []string{"localhost"},
			NotBefore:    leafNotBefore,
			NotAfter:     leafNotAfter,
			KeyUsage:     x509.KeyUsageDigitalSignature,
			ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		}
		leafDER, err := x509.CreateCertificate(rand.Reader, leafTemplate, caTemplate, &key.PublicKey, caKey)
		if err != nil {
			t.Fatalf("create %s certificate: %v", name, err)
		}
		keyDER, err := x509.MarshalECPrivateKey(key)
		if err != nil {
			t.Fatalf("marshal %s key: %v", name, err)
		}
		certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafDER})
		keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
		certFile := filepath.Join(dir, name+"-cert.pem")
		keyFile := filepath.Join(dir, name+"-key.pem")
		writeDoctorFile(t, certFile, certPEM)
		writeDoctorFile(t, keyFile, keyPEM)
		material.certPEM[name] = certPEM
		material.keyPEM[name] = keyPEM
		switch name {
		case "qaqd":
			material.config.QaqdCertFile = certFile
			material.config.QaqdKeyFile = keyFile
		case "qaq-worker":
			material.config.QaqWorkerCertFile = certFile
			material.config.QaqWorkerKeyFile = keyFile
		case "qaq-index":
			material.config.QaqIndexCertFile = certFile
			material.config.QaqIndexKeyFile = keyFile
		}
	}
	return material
}

func requireDoctorCheck(t *testing.T, report doctorResponse, name string, passed bool) doctorCheck {
	t.Helper()
	for _, check := range report.Checks {
		if check.Name == name {
			if check.Passed != passed {
				t.Fatalf("doctor check %s = %+v, want passed=%t", name, check, passed)
			}
			return check
		}
	}
	t.Fatalf("doctor checks = %+v, missing %s", report.Checks, name)
	return doctorCheck{}
}

func requireDoctorErrorCode(t *testing.T, err error, want apierr.Code) {
	t.Helper()
	var envelope *apierr.Error
	if !errors.As(err, &envelope) {
		t.Fatalf("doctor error = %T, want *apierr.Error", err)
	}
	if envelope.Code != want {
		t.Fatalf("doctor error code = %q, want %q", envelope.Code, want)
	}
}

func runDoctorOutput(t *testing.T, configPath string) (int, string) {
	t.Helper()
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	code := run([]string{"--config", configPath, "doctor"}, &stdout, &stderr)
	return code, stdout.String() + stderr.String()
}

func readDoctorFile(t *testing.T, path string) []byte {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return content
}

func writeDoctorFile(t *testing.T, path string, content []byte) {
	t.Helper()
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func removeDoctorFile(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(path); err != nil {
		t.Fatalf("remove %s: %v", path, err)
	}
}
