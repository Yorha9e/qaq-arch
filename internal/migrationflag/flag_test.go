package migrationflag

import "testing"

func TestResolvePrecedence(t *testing.T) {
	config := Config{
		DefaultMode:  ModeLegacy,
		TenantModes:  map[string]Mode{"t1": ModeDual},
		ProjectModes: map[string]Mode{"t1/p1": ModeNew},
		ScopeModes:   map[string]Mode{"t1:global": ModeLegacy},
	}
	if got := config.Resolve("t2", "", ""); got != ModeLegacy {
		t.Fatalf("default = %q", got)
	}
	if got := config.Resolve("t1", "", ""); got != ModeDual {
		t.Fatalf("tenant = %q", got)
	}
	if got := config.Resolve("t1", "p1", ""); got != ModeNew {
		t.Fatalf("project = %q", got)
	}
	if got := config.Resolve("t1", "p1", "global"); got != ModeLegacy {
		t.Fatalf("scope = %q", got)
	}
}

func TestValidateRejectsUnknownMode(t *testing.T) {
	config := Config{DefaultMode: Mode("bad")}
	if err := config.Validate(); err == nil {
		t.Fatal("unknown mode was accepted")
	}
}
