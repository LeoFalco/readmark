package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMediaFileNameStaysInDir(t *testing.T) {
	for _, c := range [][2]string{{"../../x", "a.pdf"}, {"id", "a/b.pdf"}, {"id", "../../../etc/passwd"}, {"../..", ""}} {
		name := mediaFileName(c[0], c[1])
		if strings.ContainsAny(name, `/\`) || name == ".." || name == "." {
			t.Errorf("mediaFileName(%q, %q) = %q", c[0], c[1], name)
		}
	}
}

func TestWriteFileAtomic(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.jpg")
	if err := writeFileAtomic(path, []byte("conteúdo")); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != "conteúdo" {
		t.Fatalf("got %q, %v", got, err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Errorf("temporary file left behind: %d entries", len(entries))
	}
}

func TestExtractDirectPathFromURL(t *testing.T) {
	cases := map[string]string{
		"https://mmg.whatsapp.net/v/t62.7118-24/1_2_n.enc?ccb=11-4&oh=x": "/v/t62.7118-24/1_2_n.enc",
		"https://mmg.whatsapp.net/v/t62/abc.enc":                         "/v/t62/abc.enc",
		"sem-domínio":                                                    "sem-domínio",
	}
	for in, want := range cases {
		if got := extractDirectPathFromURL(in); got != want {
			t.Errorf("extractDirectPathFromURL(%q) = %q, want %q", in, got, want)
		}
	}
}
