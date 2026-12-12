// Command releasebuild reads one Git tag per line from standard input and
// prints the next stable release tag for a patch, minor or major increment.
package main

import (
	"bufio"
	"fmt"
	"io"
	"math/big"
	"os"
	"regexp"
	"slices"
)

var stable = regexp.MustCompile(`^v([1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)

// next ignores pre-v1 history so every new release series starts at v1.0.0.
func next(tags io.Reader, bump string) (string, error) {
	index := slices.Index([]string{"major", "minor", "patch"}, bump)
	if index < 0 {
		return "", fmt.Errorf("invalid increment %q", bump)
	}

	var latest []*big.Int
	scanner := bufio.NewScanner(tags)
	for scanner.Scan() {
		fields := stable.FindStringSubmatch(scanner.Text())
		if fields == nil {
			continue
		}
		var version []*big.Int
		for _, field := range fields[1:] {
			n, _ := new(big.Int).SetString(field, 10)
			version = append(version, n)
		}
		if slices.CompareFunc(version, latest, (*big.Int).Cmp) > 0 {
			latest = version
		}
	}
	if err := scanner.Err(); err != nil {
		return "", err
	}
	if latest == nil {
		return "v1.0.0", nil
	}
	latest[index].Add(latest[index], big.NewInt(1))
	for _, n := range latest[index+1:] {
		n.SetInt64(0)
	}
	tag := fmt.Sprintf("v%d.%d.%d", latest[0], latest[1], latest[2])
	if len(tag) > 128 {
		return "", fmt.Errorf("release tag exceeds updater's 128-byte limit")
	}
	return tag, nil
}

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: releasebuild patch|minor|major")
		os.Exit(2)
	}
	tag, err := next(os.Stdin, os.Args[1])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println(tag)
}
