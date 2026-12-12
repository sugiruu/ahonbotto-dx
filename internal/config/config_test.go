package config

import (
	"os"
	"strings"
	"testing"
)

func TestLoad(t *testing.T) {
	path := t.TempDir() + "/sample"
	t.Setenv("DISCORD_TOKEN", "override")
	t.Setenv("MARKOV_MAX_LENGTH", "50")
	if err := os.WriteFile(path, []byte("DISCORD_TOKEN=secret\nexport MARKOV_MIN_LENGTH='3'\nMAX_DOWNLOAD_SIZE=500000000 # test\nCOMMAND_PREFIXES=!,?\nMARKOV_PROBABILITY_INCREASE=1,2"), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(path)
	if err != nil || c.Token != "override" || c.Markov.MinWords != 3 || c.Markov.MaxIncrease != 2 || len(c.Markov.Prefixes) != 2 || c.MaxBytes != 500000000 {
		t.Fatal("configuration mismatch", err)
	}
}
func TestInvalid(t *testing.T) {
	for k, v := range map[string]string{"DISCORD_TOKEN": "", "MARKOV_MIN_LENGTH": "51", "MARKOV_CACHE_SIZE": "0", "MAX_DOWNLOAD_SIZE": "-1", "MARKOV_PROBABILITY_INCREASE": "NaN,3"} {
		values := map[string]string{"DISCORD_TOKEN": "private"}
		values[k] = v
		_, err := parse(func(key string) string { return values[key] })
		if err == nil || strings.Contains(err.Error(), "private") {
			t.Error(k)
		}
	}
}

func TestExplicitZeroProbability(t *testing.T) {
	for _, value := range []string{"", "0,0"} {
		env := map[string]string{"DISCORD_TOKEN": "fake", "MARKOV_PROBABILITY_INCREASE": value}
		cfg, err := parse(func(name string) string { return env[name] })
		if err != nil || cfg.Markov.DisableRandomReplies != (value == "0,0") {
			t.Fatal(value, err)
		}
	}
}

func TestDownloadLimit(t *testing.T) {
	for _, tc := range []struct {
		raw   string
		valid bool
	}{{"536870912", true}, {"536870913", false}, {"9223372036854775807", false}} {
		values := map[string]string{"DISCORD_TOKEN": "test", "MAX_DOWNLOAD_SIZE": tc.raw}
		_, err := parse(func(key string) string { return values[key] })
		if (err == nil) != tc.valid {
			t.Errorf("limit %s: %v", tc.raw, err)
		}
	}
}

func TestLoadRejectsDuplicateKeys(t *testing.T) {
	t.Setenv("DISCORD_TOKEN", "process-secret")
	for _, input := range []string{
		"DISCORD_TOKEN=first-secret\n# comment\n export DISCORD_TOKEN = 'second-secret'",
		"YOUTUBE_TOKEN=first-secret\nYOUTUBE_TOKEN=first-secret",
		"unknown-secret=\nunknown-secret=second-secret",
	} {
		path := t.TempDir() + "/sample"
		if err := os.WriteFile(path, []byte(input), 0600); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(path)
		if err == nil || !strings.Contains(err.Error(), "duplicate") {
			t.Error("expected duplicate key error")
		} else if strings.Contains(err.Error(), "secret") || cfg.Token != "" || cfg.YouTube != "" {
			t.Error("duplicate exposed credentials")
		}
	}
}
