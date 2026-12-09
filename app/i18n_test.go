package main

import (
	"io/fs"
	"strings"
	"testing"
)

func TestLocalize(t *testing.T) {
	src := `<!DOCTYPE html><html lang="fr"><head><title data-en="Hi">Salut</title><meta name="d" content="fr" data-en-content="en &amp; co"></head>` +
		`<p class="x" data-en="Open <code>a > b</code> <a href='/en/'>here</a>">Ouvrir <b>ici</b></p>` +
		`<div data-en="outer"><div>in</div><div>in2</div></div><a href="/" data-en-href="/en/" hidden>x</a>` +
		`<script>if(a<b&&c>d)x='<p data-en="no">'</script><svg><path d="M0 0"/></svg></html>`
	fr := localize(src, "fr")
	en := localize(src, "en")
	for _, c := range []struct{ got, want string }{
		{fr, `<html lang="fr">`}, {fr, `<title>Salut</title>`}, {fr, `content="fr">`},
		{fr, `<p class="x">Ouvrir <b>ici</b></p>`}, {fr, `<div><div>in</div><div>in2</div></div>`}, {fr, `<a href="/" hidden>x</a>`},
		{en, `<html lang="en">`}, {en, `<title>Hi</title>`}, {en, `content="en &amp; co">`},
		{en, `<p class="x">Open <code>a > b</code> <a href='/en/'>here</a></p>`}, {en, `<div>outer</div><a href="/en/" hidden>x</a>`},
		{en, `<script>if(a<b&&c>d)x='<p data-en="no">'</script>`}, {en, `<path d="M0 0" /></svg>`},
	} {
		if !strings.Contains(c.got, c.want) {
			t.Errorf("manque %q dans\n%s", c.want, c.got)
		}
	}
}

func TestPagesBothLanguages(t *testing.T) {
	static, _ := fs.Sub(webFS, "web")
	for _, f := range []string{"index.html", "terminal.html"} {
		b, _ := fs.ReadFile(static, f)
		fr, en := localize(string(b), "fr"), localize(string(b), "en")
		if strings.Contains(fr, "data-en") || strings.Contains(en, "data-en") {
			t.Errorf("%s : attributs data-en restés dans la sortie", f)
		}
		if !strings.Contains(en, `<html lang="en"`) || strings.Contains(en, "Ce site tourne en prod. La mienne.") {
			t.Errorf("%s : version anglaise incomplète", f)
		}
		if strings.Count(en, "<script") != strings.Count(en, "</script>") || len(en) < len(b)/3 {
			t.Errorf("%s : rendu anglais tronqué", f)
		}
	}
}
