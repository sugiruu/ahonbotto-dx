package transcode

import (
	"os"
	"testing"
)

func TestOnlyIndividualFilesMounted(t *testing.T) {
	cmd := Command(t.Context(), 1)
	if cmd.Err != nil {
		t.Fatal(cmd.Err)
	}
	n := 0
	for i, arg := range cmd.Args {
		if arg != "--ro-bind" && arg != "--ro-bind-try" {
			continue
		}
		info, err := os.Stat(cmd.Args[i+1])
		if err != nil || !info.Mode().IsRegular() {
			t.Fatalf("unexpected bind %q: %v", cmd.Args[i+1], err)
		}
		n++
	}
	if n < 2 {
		t.Fatalf("missing loader or executable")
	}
}
