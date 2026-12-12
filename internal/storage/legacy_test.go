package storage

import (
	"database/sql"
	"path/filepath"
	"slices"
	"testing"

	"ahonbotto-dx/internal/markov"
)

func check(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

type schemaObject struct {
	kind, name, table string
	rootPage          int
	definition        sql.NullString
}

// snapshotSchema includes SQLite's implicit indexes, whose SQL is NULL.
func snapshotSchema(t *testing.T, db *sql.DB) []schemaObject {
	t.Helper()
	rows, err := db.Query("SELECT type,name,tbl_name,rootpage,sql FROM sqlite_schema ORDER BY type,name")
	check(t, err)
	defer rows.Close()
	var objects []schemaObject
	for rows.Next() {
		var o schemaObject
		check(t, rows.Scan(&o.kind, &o.name, &o.table, &o.rootPage, &o.definition))
		objects = append(objects, o)
	}
	check(t, rows.Err())
	return objects
}

func TestLegacy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sqlite.db")
	db, err := sql.Open("sqlite3", path)
	check(t, err)
	// Independently seed the TypeScript schema, including its nullable defaults.
	_, err = db.Exec(`
 CREATE TABLE media(filename VARCHAR(64) PRIMARY KEY,time_marked_deletion INTEGER DEFAULT NULL,completed BOOLEAN DEFAULT FALSE);
 CREATE TABLE markov_chain(id INTEGER PRIMARY KEY AUTOINCREMENT NOT NULL,guild VARCHAR(32) NOT NULL,channel VARCHAR(32) NOT NULL,enabled BOOLEAN DEFAULT FALSE);
 CREATE UNIQUE INDEX idx_markov_chain_guild ON markov_chain(guild);
 CREATE TABLE markov_chain_sentences(id VARCHAR(64) PRIMARY KEY,text TEXT NOT NULL,timestamp INTEGER NOT NULL,markov_chain_id INTEGER NOT NULL,FOREIGN KEY(markov_chain_id) REFERENCES markov_chain(id));
 CREATE INDEX idx_markov_chain_id ON markov_chain_sentences(markov_chain_id);
 CREATE INDEX idx_markov_chain_sentence_timestamp ON markov_chain_sentences(timestamp);
 INSERT INTO markov_chain VALUES(75,'18446744073709551614','42',1),(76,'12','34',0);
 INSERT INTO markov_chain_sentences VALUES('18446744073709551613','olá',1700000000123,75),('123','stale',1700000000124,76);
 INSERT INTO media VALUES('legacy',1700000000,1),('partial',NULL,0);`)
	check(t, err)
	original := snapshotSchema(t, db)
	var upgraded []schemaObject
	var version int
	check(t, db.QueryRow("PRAGMA schema_version").Scan(&version))
	check(t, db.Close())
	ctx := t.Context()
	for i := 0; i < 2; i++ {
		s, err := Open(path)
		check(t, err)
		var reopened int
		check(t, s.db.QueryRow("PRAGMA schema_version").Scan(&reopened))
		objects := snapshotSchema(t, s.db)
		if i == 0 {
			upgraded = objects
			idx := slices.IndexFunc(objects, func(o schemaObject) bool { return o.name == "idx_markov_chain_sentences_newest" })
			if idx < 0 {
				t.Fatal("missing retention index")
			}
			index := objects[idx]
			const ddl = "CREATE INDEX idx_markov_chain_sentences_newest ON markov_chain_sentences(markov_chain_id, timestamp DESC, length(id) DESC, id DESC)"
			if index.kind != "index" || index.table != "markov_chain_sentences" || index.definition.String != ddl {
				t.Fatalf("unexpected index %+v", index)
			}
			if !slices.Equal(original, slices.Concat(objects[:idx], objects[idx+1:])) {
				t.Fatalf("legacy schema changed: before %+v, after %+v", original, objects)
			}
		} else if !slices.Equal(upgraded, objects) {
			t.Fatalf("schema changed on reopen: %+v", objects)
		}
		if version+1 != reopened {
			t.Fatalf("schema changed from %d to %d", version, reopened)
		}
		sentences(t, s, markov.Chain{ID: 76}, 10, markov.Sentence{ID: "123", Text: "stale", Timestamp: 1700000000124})
		chains, err := s.Enabled(ctx)
		check(t, err)
		if len(chains) != 1 || chains[0].ID != 75 || chains[0].Guild != "18446744073709551614" || chains[0].Channel != "42" || !chains[0].Enabled {
			t.Fatalf("chains %+v", chains)
		}
		rows, err := s.Sentences(ctx, 75, 10)
		check(t, err)
		if len(rows) != 1 || rows[0].ID != "18446744073709551613" || rows[0].Text != "olá" || rows[0].Timestamp != 1700000000123 {
			t.Fatalf("sentences %+v", rows)
		}
		keys, err := s.Expired(ctx, 1700000000)
		check(t, err)
		if len(keys) != 1 || keys[0] != "legacy" {
			t.Fatalf("expired %v", keys)
		}
		hit, err := s.Complete(ctx, "legacy")
		check(t, err)
		if !hit {
			t.Fatal("lost cache entry")
		}
		check(t, s.Release(ctx, "legacy", 1700000000))
		if i == 1 {
			c := toggle(t, s, "12", "56")
			if !c.Enabled || c.ID != 76 || c.Channel != "56" {
				t.Fatal(c)
			}
			sentences(t, s, c, 10)
			sentences(t, s, chains[0], 10, rows...)
		}
		check(t, s.Close())
	}
}

func TestFreshIndexes(t *testing.T) {
	s := openTest(t, ":memory:")
	for _, index := range []struct {
		name, table, column string
		unique              bool
	}{
		{"idx_markov_chain_guild", "markov_chain", "guild", true},
		{"idx_markov_chain_id", "markov_chain_sentences", "markov_chain_id", false},
		{"idx_markov_chain_sentence_timestamp", "markov_chain_sentences", "timestamp", false},
	} {
		var column string
		var unique bool
		err := s.db.QueryRow(`SELECT i."unique", c.name FROM pragma_index_list(@tableName) i
 JOIN pragma_index_info(i.name) c WHERE i.name=@indexName`, sql.Named("tableName", index.table), sql.Named("indexName", index.name)).Scan(&unique, &column)
		check(t, err)
		if column != index.column || unique != index.unique {
			t.Errorf("%s indexed %s unique=%v", index.name, column, unique)
		}
	}
}
