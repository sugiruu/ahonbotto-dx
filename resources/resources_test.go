package resources

import (
	"crypto/sha256"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"testing"
)

func TestEmbeddedManifest(t *testing.T) {
	expected, err := os.ReadFile("SHA256SUMS")
	if err != nil {
		t.Fatal(err)
	}
	var actual strings.Builder
	err = fs.WalkDir(FS, ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := FS.ReadFile(path)
		if err != nil {
			return err
		}
		fmt.Fprintf(&actual, "%x  resources/%s\n", sha256.Sum256(data), path)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if actual.String() != string(expected) {
		t.Fatalf("embedded files differ from the pinned manifest:\n%s", actual.String())
	}
}
