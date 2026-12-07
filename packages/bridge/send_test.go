package main

import (
	"os"
	"path/filepath"
	"testing"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
)

func TestReadMediaFileRefusesSecrets(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	write := func(p string) string {
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	photo := write(filepath.Join(dir, "fotos", "a.jpg"))
	downloaded := write(filepath.Join("store", "5511999@s.whatsapp.net", "b.jpg"))
	key := write(filepath.Join(dir, ".ssh", "id_rsa"))
	token := write(filepath.Join("store", "api_token"))
	link := filepath.Join(dir, "inocente.txt")
	if err := os.Symlink(key, link); err != nil {
		t.Fatal(err)
	}

	for _, p := range []string{photo, downloaded} {
		if _, err := readMediaFile(p); err != nil {
			t.Errorf("%s refused: %v", p, err)
		}
	}
	for _, p := range []string{key, token, filepath.Join(dir, "store", "api_token"), link, filepath.Join(dir, "fotos")} {
		if _, err := readMediaFile(p); err == nil {
			t.Errorf("%s was accepted", p)
		}
	}
}

// Depois de um logout o Store.ID fica nil, e reagir ou responder a uma mensagem minha não pode entrar em pânico.
func TestSenderJIDAfterLogout(t *testing.T) {
	client := &whatsmeow.Client{Store: &store.Device{}}
	if got := senderJID(client, "5511999", true); got != types.EmptyJID {
		t.Errorf("senderJID = %v, want empty", got)
	}
}
