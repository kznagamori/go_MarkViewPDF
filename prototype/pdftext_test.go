package main

import (
	"strings"
	"testing"

	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/types"
)

func TestSharedGlyphKeepsEachUnicodeSpelling(t *testing.T) {
	fonts := types.Dict{"F1": types.Name("source"), "F2": types.Name("fallback")}
	input := "/F1 12 Tf <0010> Tj\n" +
		"/Span <</ActualText <FEFF9752>>> BDC <0010> Tj EMC\n" +
		"/Span <</ActualText <FEFF2ED8>>> BDC <0010> Tj EMC\n" +
		"/Span <</ActualText <FEFF884C>>> BDC /F2 14 Tf 1 0 0 1 20 32 Tm <0010> Tj EMC\n" +
		"<0010> Tj"
	var aliases []*unicodeFont
	result := string(applyActualText([]byte(input), fonts, &aliases))
	if len(aliases) != 3 {
		t.Fatalf("got %d aliases, want three distinct mappings", len(aliases))
	}
	for i, want := range []string{"9752", "2ED8", "884C"} {
		if got := aliases[i].chars["0010"]; got != want {
			t.Errorf("alias %d maps the glyph to %q, want %q", i, got, want)
		}
	}
	if aliases[2].base != "F2" || !strings.Contains(result, "20 32 Tm /MVUnicode3 14 Tf <0010> Tj") ||
		!strings.HasPrefix(result, "/F1 12 Tf <0010> Tj") || !strings.HasSuffix(result, "/F2 14 Tf EMC\n<0010> Tj") {
		t.Errorf("unexpected positioning or font for an unmarked glyph:\n%s", result)
	}
}

func TestCodeIndentAndSupplementaryCharacter(t *testing.T) {
	row := &visualRow{Chars: []codeChar{{" ", 0, 5}, {"\t", 5, 20}, {"𠮷", 20, 30}, {"a", 30, 35}}}
	blank := &visualRow{Chars: []codeChar{{" ", 0, 5}}}
	lines := copyLines([]codeBlock{{Lines: [][]*visualRow{{row}, {blank}, {}}}})
	if len(lines) != 1 {
		t.Fatalf("got %d lines with printed ink, want one", len(lines))
	}
	glyphs := glyphsFor(lines[0].rows)
	if len(glyphs) != 2 || unicodeHex(glyphs[0].Text) != "00200009d842dfb7" || glyphs[1].Text != "a" {
		t.Errorf("wrong source text for printed glyphs: %+v", glyphs)
	}
}
