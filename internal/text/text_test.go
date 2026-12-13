package text

import (
	"strings"
	"testing"
)

func handle(t *testing.T, r Request) Response {
	t.Helper()
	got, err := Handle(r)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestAboutAndKaren(t *testing.T) {
	about := handle(t, Request{Name: "about", AvatarURL: "https://example.org/bot.png"})
	if !strings.Contains(about.Description, "Versão dev") {
		t.Errorf("missing development version in %q", about.Description)
	}
	if about.ThumbnailURL != "https://example.org/bot.png" || !strings.Contains(about.Description, "Licença") || !strings.Contains(about.Description, "WTFPL") || about.URL != "https://github.com/skiptirengu/ahonbotto" {
		t.Errorf("about = %+v", about)
	}
	k := handle(t, Request{Name: "karen"})
	if k.Attachment != "karen.png" || k.ImageURL != "attachment://karen.png" || k.Title != "muu" {
		t.Errorf("karen = %+v", k)
	}
}

func TestAvatarReplacesSize(t *testing.T) {
	got := handle(t, Request{Name: "avatar", AvatarURL: "https://example.org/a.gif?size=32&animated=true"})
	if got.ImageURL != "https://example.org/a.gif?animated=true&size=1024" {
		t.Error(got.ImageURL)
	}
	for _, size := range []string{"256", "1024", "2048"} {
		if !strings.Contains(got.Description, "["+size+" x "+size+"](https://example.org/a.gif?animated=true&size="+size+")") {
			t.Error(got.Description)
		}
	}
	for _, invalid := range []string{"", "file:///avatar", "https://"} {
		if _, err := Handle(Request{Name: "avatar", AvatarURL: invalid}); err == nil {
			t.Errorf("accepted %q", invalid)
		}
	}
}

func TestHelpAndUsage(t *testing.T) {
	catalog := []Command{{Name: "usage", Description: "Mostra como usar um comando", Usage: "<comando>"}, {Name: "stop", Voice: true}, {Name: "about"}, {Name: "next", Voice: true}}
	help := handle(t, Request{Name: "help", Catalog: catalog})
	if !strings.Contains(help.Description, "/next /stop") || !strings.Contains(help.Description, "/about /usage") || !strings.Contains(help.Content, "/usage") || catalog[0].Name != "usage" {
		t.Errorf("%+v catalog %v", help, catalog)
	}
	for arg, want := range map[string]string{" /UsAgE ": "Mostra como usar um comando", "": "Informe", "xyz": "desconhecido"} {
		got := handle(t, Request{Name: "usage", Argument: arg, Catalog: catalog})
		if !strings.Contains(got.Description, want) || (arg == " /UsAgE " && got.Title != "/usage <comando>") {
			t.Errorf("%q = %+v", arg, got)
		}
	}
}

func TestRola(t *testing.T) {
	for id, want := range map[string]string{"12345": "Num foi", "11122": "Duplos!", "1222": "Triplos!", "90000": "Quads do deabo!", "11": "Duplos!"} {
		got := handle(t, Request{Name: "rola", InteractionID: id})
		if got.Content != want+" ("+id+")" {
			t.Error(got.Content)
		}
	}
	for _, r := range []Request{{Name: "rola"}, {Name: "rola", InteractionID: "aaaa"}, {Name: "unknown"}} {
		if _, err := Handle(r); err == nil {
			t.Errorf("accepted %+v", r)
		}
	}
}
