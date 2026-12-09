package main

import (
	"html"
	"strings"
)

// Les pages sont écrites une fois, en français, avec la traduction anglaise à côté :
//   data-en="…"          remplace le contenu de l'élément (HTML)
//   data-en-<attribut>="…" remplace (ou ajoute) l'attribut
// localize produit la page d'une langue côté serveur, pour que les moteurs de recherche et
// les aperçus de partage voient le bon texte sans exécuter de JavaScript. Les attributs
// data-en* disparaissent de la sortie dans les deux langues.

type tagAttr struct {
	name, val string
	hasVal    bool
}

func isLetter(c byte) bool { return c|0x20 >= 'a' && c|0x20 <= 'z' }

// parseTag lit la balise ouvrante qui commence en src[i] ('<' suivi d'une lettre).
// Les valeurs entre guillemets peuvent contenir '<' et '>'.
func parseTag(src string, i int) (name string, attrs []tagAttr, selfClose bool, end int) {
	p := i + 1
	for p < len(src) && (isLetter(src[p]) || src[p] >= '0' && src[p] <= '9' || src[p] == '-') {
		p++
	}
	name = strings.ToLower(src[i+1 : p])
	for p < len(src) {
		switch c := src[p]; {
		case c == '>':
			return name, attrs, selfClose, p + 1
		case c == ' ' || c == '\n' || c == '\t' || c == '\r':
			p++
		case c == '/':
			selfClose = true
			p++
		default:
			s := p
			for p < len(src) && !strings.ContainsRune(" \n\t\r=>/", rune(src[p])) {
				p++
			}
			a := tagAttr{name: strings.ToLower(src[s:p])}
			if p < len(src) && src[p] == '=' {
				p++
				a.hasVal = true
				if p < len(src) && (src[p] == '"' || src[p] == '\'') {
					q := src[p]
					e := strings.IndexByte(src[p+1:], q)
					if e < 0 {
						return name, attrs, selfClose, -1
					}
					a.val = src[p+1 : p+1+e]
					if q == '\'' {
						a.val = strings.ReplaceAll(a.val, `"`, "&quot;")
					}
					p += e + 2
				} else {
					s := p
					for p < len(src) && !strings.ContainsRune(" \n\t\r>", rune(src[p])) {
						p++
					}
					a.val = src[s:p]
				}
			}
			attrs = append(attrs, a)
		}
	}
	return name, attrs, selfClose, -1
}

var rawText = map[string]bool{"script": true, "style": true, "title": true, "textarea": true}

// closeOf renvoie l'index de la balise fermante qui correspond à l'élément name ouvert avant from.
func closeOf(src, name string, from int) int {
	open, cls, depth := "<"+name, "</"+name, 1
	for p := from; ; {
		c := strings.Index(src[p:], cls)
		if c < 0 {
			return -1
		}
		c += p
		if !rawText[name] {
			for o := strings.Index(src[p:c], open); o >= 0; o = strings.Index(src[p:c], open) {
				o += p
				if n := src[o+len(open)]; n == ' ' || n == '>' || n == '\n' {
					depth++
				}
				p = o + len(open)
			}
		}
		if depth--; depth == 0 {
			return c
		}
		p = c + len(cls)
	}
}

func localize(src, lang string) string {
	en := lang == "en"
	var b strings.Builder
	b.Grow(len(src))
	for i := 0; i < len(src); {
		j := strings.IndexByte(src[i:], '<')
		if j < 0 {
			b.WriteString(src[i:])
			break
		}
		b.WriteString(src[i : i+j])
		i += j
		if strings.HasPrefix(src[i:], "<!--") {
			k := strings.Index(src[i:], "-->")
			if k < 0 {
				b.WriteString(src[i:])
				break
			}
			b.WriteString(src[i : i+k+3])
			i += k + 3
			continue
		}
		if i+1 >= len(src) || !isLetter(src[i+1]) { // </x>, <!DOCTYPE …>, a < b
			b.WriteByte('<')
			i++
			continue
		}
		name, attrs, selfClose, end := parseTag(src, i)
		if end < 0 {
			b.WriteString(src[i:])
			break
		}
		var tr *string
		over := map[string]string{}
		var keep []tagAttr
		for _, a := range attrs {
			switch {
			case a.name == "data-en":
				v := html.UnescapeString(a.val)
				tr = &v
			case strings.HasPrefix(a.name, "data-en-"):
				over[strings.TrimPrefix(a.name, "data-en-")] = a.val
			default:
				keep = append(keep, a)
			}
		}
		if name == "html" {
			over["lang"] = lang
		}
		if en || name == "html" {
			for k, v := range over {
				if k == "lang" && name == "html" {
					v = lang
				}
				found := false
				for n := range keep {
					if keep[n].name == k {
						keep[n].val, keep[n].hasVal, found = v, true, true
					}
				}
				if !found {
					keep = append(keep, tagAttr{name: k, val: v, hasVal: true})
				}
			}
		}
		b.WriteString("<" + src[i+1:i+1+len(name)])
		for _, a := range keep {
			b.WriteString(" " + a.name)
			if a.hasVal {
				b.WriteString(`="` + a.val + `"`)
			}
		}
		if selfClose {
			b.WriteString(" /")
		}
		b.WriteByte('>')
		i = end
		switch {
		case tr != nil && en:
			if c := closeOf(src, name, i); c >= 0 {
				b.WriteString(*tr)
				i = c
			}
		case rawText[name]:
			if c := closeOf(src, name, i); c >= 0 {
				b.WriteString(src[i:c])
				i = c
			}
		}
	}
	return b.String()
}
