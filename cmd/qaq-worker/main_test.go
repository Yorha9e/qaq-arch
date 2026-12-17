package main

import (
	"testing"

	"github.com/Yorha9e/qaq-arch/internal/config"
)

func TestConfiguredAdminListenAddress(t *testing.T) {
	tests := []struct {
		name    string
		service config.ServiceConfig
		want    string
		wantErr bool
	}{
		{name: "ipv4 derived", service: config.ServiceConfig{Listen: "127.0.0.1:8081"}, want: "127.0.0.1:9081"},
		{name: "ipv6 derived", service: config.ServiceConfig{Listen: "[::1]:8081"}, want: "[::1]:9081"},
		{name: "explicit", service: config.ServiceConfig{Listen: "127.0.0.1:8081", AdminListen: "127.0.0.1:19081"}, want: "127.0.0.1:19081"},
		{name: "invalid", service: config.ServiceConfig{Listen: "127.0.0.1"}, wantErr: true},
		{name: "overflow", service: config.ServiceConfig{Listen: "127.0.0.1:65535"}, wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := test.service.AdminListenAddress()
			if test.wantErr {
				if err == nil {
					t.Fatalf("AdminListenAddress() = %q, want error", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("AdminListenAddress(): %v", err)
			}
			if got != test.want {
				t.Fatalf("AdminListenAddress() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestNewEmbedderSelectsDeterministicDev(t *testing.T) {
	embedder := newEmbedder(config.EmbeddingConfig{
		Model:     "deterministic-dev",
		Dimension: 8,
		TimeoutMS: 1000,
	})
	if embedder.Model() != "deterministic-dev" || embedder.Dimension() != 8 {
		t.Fatalf("embedder = model:%q dimension:%d", embedder.Model(), embedder.Dimension())
	}
}

func TestNewEmbedderSelectsOpenAICompatibleClient(t *testing.T) {
	embedder := newEmbedder(config.EmbeddingConfig{
		BaseURL:   "http://127.0.0.1:11434/v1",
		Model:     "approved-model",
		Dimension: 768,
		TimeoutMS: 1000,
	})
	if embedder.Model() != "approved-model" || embedder.Dimension() != 768 {
		t.Fatalf("embedder = model:%q dimension:%d", embedder.Model(), embedder.Dimension())
	}
}
