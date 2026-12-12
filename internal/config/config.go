// Package config loads the legacy environment without evaluating shell code.
package config

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"strings"

	"ahonbotto-dx/internal/markov"
)

// Config holds startup settings. Token and YouTube contain credentials.
type Config struct {
	Token, YouTube, Database, Cache string
	MaxBytes                        int64
	Markov                          markov.Config
}

// Load reads KEY=value pairs from path and gives process variables precedence.
// Keys must be unique after trimming whitespace and removing an optional
// export prefix, even when the process overrides the value.
// The file is optional when the environment supplies DISCORD_TOKEN.
func Load(path string) (Config, error) {
	return load(path, true)
}

// LoadFile reads a required environment file without process overrides.
func LoadFile(path string) (Config, error) {
	return load(path, false)
}

func load(path string, process bool) (Config, error) {
	f, err := os.Open(path)
	if err != nil {
		if !process || !os.IsNotExist(err) {
			return Config{}, err
		}
		return parse(os.Getenv)
	}
	defer f.Close()
	values, err := readValues(f)
	if err != nil {
		return Config{}, err
	}
	get := func(key string) string {
		if val, ok := os.LookupEnv(key); process && ok {
			return val
		}
		return values[key]
	}
	return parse(get)
}

// ReadSettings validates file settings without process overrides and returns
// only the keys consumed by the native bot that were present in the input.
func ReadSettings(r io.Reader) (map[string]string, error) {
	values, err := readValues(r)
	if err != nil {
		return nil, err
	}
	used := make(map[string]string)
	_, err = parse(func(key string) string {
		if v, ok := values[key]; ok {
			used[key] = v
		}
		return values[key]
	})
	if err != nil {
		return nil, err
	}
	return used, nil
}

func readValues(f io.Reader) (map[string]string, error) {
	values := make(map[string]string)
	scanner := bufio.NewScanner(f)
	for lineNo := 1; scanner.Scan(); lineNo++ {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(strings.TrimPrefix(line, "export "), "=")
		if !ok {
			return nil, errors.New("expected KEY=value in environment file")
		}
		k = strings.TrimSpace(k)
		if _, exists := values[k]; exists {
			return nil, fmt.Errorf("duplicate environment key on line %d", lineNo)
		}
		v = strings.TrimSpace(v)
		if len(v) >= 2 && (v[0] == '"' || v[0] == 39) && v[len(v)-1] == v[0] {
			v = v[1 : len(v)-1]
		} else {
			v, _, _ = strings.Cut(v, " #")
		}
		values[k] = strings.TrimSpace(v)
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return values, nil
}

func positive[T ~int | ~int64](get func(string) string, key string, fallback T) (T, error) {
	raw := get(key)
	if raw == "" {
		return fallback, nil
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n <= 0 || int64(T(n)) != n {
		return 0, fmt.Errorf("invalid %s", key)
	}
	return T(n), nil
}

func parse(get func(string) string) (Config, error) {
	c := Config{Token: get("DISCORD_TOKEN"), YouTube: get("YOUTUBE_TOKEN"), Database: "runtime/db/sqlite.db", Cache: "runtime/http-cache"}
	if strings.TrimSpace(c.Token) == "" {
		return Config{}, errors.New("DISCORD_TOKEN is required")
	}
	var err error
	c.MaxBytes, err = positive(get, "MAX_DOWNLOAD_SIZE", int64(96<<20))
	if err != nil {
		return Config{}, err
	}
	if c.MaxBytes > 512<<20 {
		return Config{}, errors.New("MAX_DOWNLOAD_SIZE exceeds 512 MiB")
	}
	m := &c.Markov
	if p := get("COMMAND_PREFIXES"); p != "" {
		for prefix := range strings.SplitSeq(p, ",") {
			if prefix = strings.TrimSpace(prefix); prefix != "" {
				m.Prefixes = append(m.Prefixes, prefix)
			}
		}
	}
	m.Limit, err = positive(get, "MARKOV_CACHE_SIZE", 3500)
	if err != nil {
		return Config{}, err
	}
	m.MinWords, err = positive(get, "MARKOV_MIN_LENGTH", 10)
	if err != nil {
		return Config{}, err
	}
	m.MaxWords, err = positive(get, "MARKOV_MAX_LENGTH", 50)
	if err != nil {
		return Config{}, err
	}
	if m.MinWords > m.MaxWords {
		return Config{}, errors.New("invalid Markov length bounds")
	}
	if p := get("MARKOV_PROBABILITY_INCREASE"); p != "" {
		lo, hi, _ := strings.Cut(p, ",")
		a, e1 := strconv.ParseFloat(strings.TrimSpace(lo), 64)
		b, e2 := strconv.ParseFloat(strings.TrimSpace(hi), 64)
		if e1 != nil || e2 != nil || math.IsNaN(a) || math.IsNaN(b) || a < 0 || a > b || b > 100 {
			return Config{}, errors.New("invalid MARKOV_PROBABILITY_INCREASE")
		}
		m.MinIncrease, m.MaxIncrease = a, b
		m.DisableRandomReplies = a == 0 && b == 0
	}
	return c, nil
}
