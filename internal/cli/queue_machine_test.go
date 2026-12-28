package cli

import (
	"testing"

	"github.com/djalmajr/soho/internal/platform"
)

func TestQueueMachineConfigGetDefaults(t *testing.T) {
	env, cwd := commandFixture(t)
	for key, want := range map[string]string{
		"queue_max_load_per_core":     "1.5\n",
		"queue_min_memory_percent":    "10\n",
		"queue_pressure_wait_minutes": "5\n",
	} {
		code, out, errOut := runIn(t, []string{"config", "get", key}, env, cwd)
		if code != 0 || out != want || errOut != "" {
			t.Fatalf("config get %s: code=%d out=%q err=%q, want %q", key, code, out, errOut, want)
		}
	}
}

func TestQueueMachineConfigGetUserValue(t *testing.T) {
	env, cwd := commandFixture(t)
	writeConfigFile(t, platform.UserConfigPath(platform.Current(), env), "queue_max_load_per_core=.5\nqueue_min_memory_percent=0\nqueue_pressure_wait_minutes=0\n")
	for key, want := range map[string]string{
		"queue_max_load_per_core":     ".5\n",
		"queue_min_memory_percent":    "0\n",
		"queue_pressure_wait_minutes": "0\n",
	} {
		code, out, errOut := runIn(t, []string{"config", "get", key}, env, cwd)
		if code != 0 || out != want || errOut != "" {
			t.Fatalf("config get %s: code=%d out=%q err=%q, want %q", key, code, out, errOut, want)
		}
	}
}

func TestBuildQueueRunConfigMachineValues(t *testing.T) {
	env, _ := commandFixture(t)
	cfg, code := buildQueueRunConfig(env)
	if code != 0 || cfg.MaxLoadPerCore != 1.5 || cfg.MinMemoryPercent != 10 || cfg.PressureWait.String() != "5m0s" {
		t.Fatalf("defaults cfg=%+v code=%d", cfg, code)
	}
	writeConfigFile(t, platform.UserConfigPath(platform.Current(), env), "queue_max_load_per_core=1\nqueue_min_memory_percent=90\nqueue_pressure_wait_minutes=1440\n")
	cfg, code = buildQueueRunConfig(env)
	if code != 0 || cfg.MaxLoadPerCore != 1 || cfg.MinMemoryPercent != 90 || cfg.PressureWait.String() != "24h0m0s" {
		t.Fatalf("values cfg=%+v code=%d", cfg, code)
	}
}

func TestBuildQueueRunConfigMachineInvalid(t *testing.T) {
	for _, kv := range []string{
		"queue_max_load_per_core=-1", "queue_max_load_per_core=1,5",
		"queue_max_load_per_core=nan", "queue_max_load_per_core=inf",
		"queue_max_load_per_core=999999999999999999999",
		"queue_min_memory_percent=91", "queue_min_memory_percent=-1",
		"queue_min_memory_percent=1.5", "queue_pressure_wait_minutes=1441",
		"queue_pressure_wait_minutes=-1",
	} {
		env, _ := commandFixture(t)
		writeConfigFile(t, platform.UserConfigPath(platform.Current(), env), kv+"\n")
		if _, code := buildQueueRunConfig(env); code != 2 {
			t.Fatalf("%s: code=%d, want 2", kv, code)
		}
	}
}
