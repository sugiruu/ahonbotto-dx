package migrate

import (
	"bytes"
	"database/sql"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ahonbotto-dx/internal/config"
	"ahonbotto-dx/internal/storage"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	check(t, err)
	return string(b)
}

func TestPrepareReadOnlyWAL(t *testing.T) {
	root := t.TempDir()
	live := filepath.Join(root, "live")
	db, err := sql.Open("sqlite3", live)
	check(t, err)
	defer db.Close()
	_, err = db.Exec(`PRAGMA journal_mode=WAL;
 CREATE TABLE media(filename,time_marked_deletion,completed);
 CREATE TABLE markov_chain(id,guild,channel,enabled);
 CREATE TABLE markov_chain_sentences(id,text,timestamp,markov_chain_id);
 PRAGMA wal_checkpoint(TRUNCATE);
 INSERT INTO markov_chain_sentences VALUES('123','olá',1700000000123,75);`)
	check(t, err)
	legacy := filepath.Join(root, "old ?#")
	src := filepath.Join(legacy, storage.DefaultPath)
	check(t, os.MkdirAll(filepath.Dir(src), 0700))
	for _, s := range []string{"", "-wal"} {
		check(t, os.WriteFile(src+s, []byte(read(t, live+s)), 0400))
	}
	check(t, os.WriteFile(filepath.Join(legacy, ".env"), []byte("export DISCORD_TOKEN='fixture'\nYOUTUBE_TOKEN=example\nMARKOV_PROBABILITY_INCREASE=0,0\nCOMMAND_PREFIXES='!, #,?'\nUNRELATED=private\n"), 0400))
	t.Setenv("DISCORD_TOKEN", "process")
	t.Setenv("MARKOV_CACHE_SIZE", "invalid")
	dest := filepath.Join(root, "new ?#")
	check(t, Prepare(t.Context(), legacy, dest))
	env := filepath.Join(dest, ".env")
	cfg, err := config.LoadFile(env)
	check(t, err)
	if cfg.Token != "fixture" || cfg.YouTube != "example" || !cfg.Markov.DisableRandomReplies || len(cfg.Markov.Prefixes) != 3 || strings.Contains(read(t, env), "private") {
		t.Fatal("settings changed")
	}
	dst := filepath.Join(dest, storage.DefaultPath)
	for _, path := range []string{env, dst} {
		info, err := os.Stat(path)
		check(t, err)
		if info.Mode().Perm() != 0600 {
			t.Fatal(info.Mode())
		}
	}
	for _, s := range []string{"", "-wal"} {
		if read(t, src+s) != read(t, live+s) {
			t.Fatal("source changed")
		}
	}
	if _, err := os.Stat(src + "-shm"); !os.IsNotExist(err) {
		t.Fatal("source shared memory created")
	}
	standalone := filepath.Join(root, "standalone")
	check(t, os.WriteFile(standalone, []byte(read(t, dst)), 0600))
	copyDB, err := sql.Open("sqlite3", standalone)
	check(t, err)
	defer copyDB.Close()
	var text string
	check(t, copyDB.QueryRow("SELECT text FROM markov_chain_sentences WHERE timestamp=1700000000123").Scan(&text))
	if text != "olá" {
		t.Fatal("lost WAL transaction")
	}
	if Prepare(t.Context(), legacy, dest) == nil || Snapshot(t.Context(), src, dst) == nil {
		t.Fatal("overwrote destination")
	}
}

func TestEnvironment(t *testing.T) {
	dir := t.TempDir()
	src, dst := dir+"/input", dir+"/output"
	t.Setenv("DISCORD_TOKEN", "override")
	for _, v := range []string{"OTHER=private", "DISCORD_TOKEN=private\nDISCORD_TOKEN=duplicate", "DISCORD_TOKEN=private\nMARKOV_MIN_LENGTH=90"} {
		check(t, os.WriteFile(src, []byte(v), 0600))
		if err := Environment(src, dst); err == nil || strings.Contains(err.Error(), "private") {
			t.Fatal("invalid environment accepted or disclosed")
		}
	}
	check(t, os.WriteFile(src, []byte("DISCORD_TOKEN=$(false)\nOTHER=private"), 0600))
	check(t, os.Symlink(src, dir+"/link"))
	check(t, os.Symlink(dir, dir+"/parent"))
	check(t, os.Symlink(dst, dir+"/dangling"))
	for _, p := range [][2]string{{dir + "/link", dst}, {src, dir + "/dangling"}, {dir + "/parent/input", dst}, {src, dir + "/parent/output"}, {src, src}} {
		if Environment(p[0], p[1]) == nil {
			t.Fatal("unsafe path accepted")
		}
	}
	check(t, Environment(src, dst))
	if read(t, dst) != "DISCORD_TOKEN=\"$(false)\"\n" {
		t.Fatal("unexpected output")
	}
}

func TestPrepareFailure(t *testing.T) {
	root := t.TempDir()
	old, dst := root+"/old", root+"/new"
	check(t, os.MkdirAll(old+"/runtime/db", 0700))
	check(t, os.WriteFile(old+"/.env", []byte("DISCORD_TOKEN=fixture"), 0600))
	for _, data := range []string{"", "corrupt"} {
		check(t, os.WriteFile(filepath.Join(old, storage.DefaultPath), []byte(data), 0600))
		if Prepare(t.Context(), old, dst) == nil {
			t.Fatal("invalid database accepted")
		}
		if _, err := os.Stat(dst); !os.IsNotExist(err) {
			t.Fatal("partial stage left behind")
		}
	}
}

func TestWALResetAndCorruption(t *testing.T) {
	root := t.TempDir()
	live := root + "/live"
	db, err := sql.Open("sqlite3", live)
	check(t, err)
	defer db.Close()
	_, err = db.Exec(`PRAGMA journal_mode=WAL;
 CREATE TABLE media(filename,time_marked_deletion,completed);
 CREATE TABLE markov_chain(id,guild,channel,enabled);
 CREATE TABLE markov_chain_sentences(id,text,timestamp,markov_chain_id);
 INSERT INTO media VALUES('prior',NULL,0);
 PRAGMA wal_checkpoint(RESTART);
 INSERT INTO media VALUES('latest',NULL,1);`)
	check(t, err)
	main := []byte(read(t, live))
	wal := []byte(read(t, live+"-wal"))
	frame := 24 + int(binary.BigEndian.Uint32(wal[8:]))
	if len(wal) < 32+2*frame || bytes.Equal(wal[40:48], wal[40+frame:48+frame]) {
		t.Fatal("fixture lacks old WAL generation")
	}
	src := root + "/input"
	check(t, os.WriteFile(src, main, 0600))
	check(t, os.WriteFile(src+"-wal", wal, 0600))
	check(t, Snapshot(t.Context(), src, root+"/good"))
	recovered, err := sql.Open("sqlite3", root+"/good")
	check(t, err)
	defer recovered.Close()
	var count int
	check(t, recovered.QueryRow("SELECT count(*) FROM media").Scan(&count))
	if count != 2 {
		t.Fatal("lost reset WAL transaction")
	}
	for _, tc := range []struct {
		name   string
		offset int
	}{
		{"magic", 0}, {"header checksum", 24}, {"frame salt", 44}, {"frame checksum", 48}, {"page content", 60}, {"short header", -9}, {"short frame", -(32 + frame - 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			broken := bytes.Clone(wal)
			if tc.offset < 0 {
				broken = broken[:-tc.offset]
			} else {
				broken[tc.offset] ^= 1
			}
			check(t, os.WriteFile(src+"-wal", broken, 0600))
			dst := root + "/invalid"
			if err := Snapshot(t.Context(), src, dst); !errors.Is(err, errWAL) {
				t.Fatalf("expected WAL rejection, got %v", err)
			}
			if _, err := os.Stat(dst); !os.IsNotExist(err) {
				t.Fatal("published corrupt snapshot")
			}
		})
	}
}

func TestPublishRequiresDatabaseBeforeSettings(t *testing.T) {
	t.Chdir(t.TempDir())
	check(t, os.MkdirAll("stage/runtime/db", 0700))
	check(t, os.MkdirAll("runtime/db", 0700))
	check(t, os.WriteFile("stage/.env", []byte("new"), 0600))
	if err := publish("stage"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	} else if path, ok := errors.AsType[*os.LinkError](err); !ok || path.New != storage.DefaultPath {
		t.Fatalf("expected database as first link, got %v", err)
	}
	if _, err := os.Stat(".env"); !os.IsNotExist(err) {
		t.Fatal("published credentials without data")
	}
	check(t, os.WriteFile(filepath.Join("stage", storage.DefaultPath), nil, 0600))
	check(t, os.WriteFile(".env", []byte("existing"), 0600))
	if err := publish("stage"); !errors.Is(err, os.ErrExist) || read(t, ".env") != "existing" {
		t.Fatalf("expected settings conflict, got %v", err)
	}
	if _, err := os.Stat(storage.DefaultPath); !os.IsNotExist(err) {
		t.Fatal("database was not rolled back")
	}
}
