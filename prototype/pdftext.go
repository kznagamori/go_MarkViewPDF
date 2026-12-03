package main

import (
	"bytes"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"

	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/types"
)

// Chromium marks a single glyph with ActualText when it shares a shape with
// another Unicode spelling. It may select the font inside the marked span.
const fontSelection = `/([A-Za-z0-9_.+-]+)\s+([0-9.]+)\s+Tf\b`

var chromiumText = regexp.MustCompile(fontSelection + `|/Span\s*<<\s*/ActualText\s*<[Ff][Ee][Ff][Ff]((?:[[:xdigit:]]{4})+)>\s*>>\s*BDC\s*((?:(?:/[\w.+-]+\s+[0-9.]+\s+Tf|(?:` + pdfNumber + `\s+){6}Tm|(?:` + pdfNumber + `\s+){2}Td)\s*)*)<([[:xdigit:]]{4})>\s*Tj\s*EMC\b`)
var selectedFont = regexp.MustCompile(fontSelection)

type unicodeFont struct {
	name, base string
	chars      map[string]string
}

func makeStream(ctx *model.Context, content []byte) (*types.IndirectRef, error) {
	return streamRef(ctx, content, nil)
}

func unicodeMap(ctx *model.Context, name, first, last string, chars map[string]string) (*types.IndirectRef, error) {
	var cmap strings.Builder
	fmt.Fprintf(&cmap, "/CIDInit /ProcSet findresource begin 12 dict begin begincmap\n/CIDSystemInfo <</Registry (Adobe) /Ordering (UCS) /Supplement 0>> def\n/CMapName /%s def /CMapType 2 def\n1 begincodespacerange <%s> <%s> endcodespacerange\n", name, first, last)
	keys := make([]string, 0, len(chars))
	for cid := range chars {
		keys = append(keys, cid)
	}
	sort.Strings(keys)
	for len(keys) > 0 {
		count := min(100, len(keys))
		fmt.Fprintf(&cmap, "%d beginbfchar\n", count)
		for _, cid := range keys[:count] {
			fmt.Fprintf(&cmap, "<%s> <%s>\n", cid, chars[cid])
		}
		cmap.WriteString("endbfchar\n")
		keys = keys[count:]
	}
	cmap.WriteString("endcmap CMapName currentdict /CMap defineresource pop end end\n")
	return makeStream(ctx, []byte(cmap.String()))
}

func (f unicodeFont) install(ctx *model.Context, fonts types.Dict) error {
	original, err := ctx.DereferenceDict(fonts[f.base])
	if err != nil || original == nil {
		return fmt.Errorf("PDF font resource %q is unavailable", f.base)
	}
	ref, err := unicodeMap(ctx, f.name, "0000", "FFFF", f.chars)
	if err != nil {
		return err
	}
	// The original and alias share the embedded font program, advances and
	// CIDToGIDMap. Unmarked uses of the same glyph keep their original meaning.
	alias := original.Clone().(types.Dict)
	alias["ToUnicode"] = *ref
	ref, err = ctx.IndRefForNewObject(alias)
	if err == nil {
		fonts[f.name] = *ref
	}
	return err
}

func applyActualText(content []byte, fonts types.Dict, aliases *[]*unicodeFont) []byte {
	var base, size string
	return chromiumText.ReplaceAllFunc(content, func(token []byte) []byte {
		m := chromiumText.FindSubmatch(token)
		if m[1] != nil {
			base, size = string(m[1]), string(m[2])
			return token
		}
		for _, selection := range selectedFont.FindAllSubmatch(m[4], -1) {
			base, size = string(selection[1]), string(selection[2])
		}
		if fonts[base] == nil {
			return token
		}
		cid, unicode := strings.ToUpper(string(m[5])), strings.ToUpper(string(m[3]))
		var chosen *unicodeFont
		for _, f := range *aliases {
			if f.base == base && (f.chars[cid] == "" || f.chars[cid] == unicode) {
				chosen = f
				break
			}
		}
		if chosen == nil {
			n := len(*aliases) + 1
			name := fmt.Sprintf("MVUnicode%d", n)
			for fonts[name] != nil {
				n++
				name = fmt.Sprintf("MVUnicode%d", n)
			}
			chosen = &unicodeFont{name: name, base: base, chars: map[string]string{}}
			*aliases = append(*aliases, chosen)
			fonts[name] = fonts[base] // Reserve the resource until its CMap is written.
		}
		chosen.chars[cid] = unicode
		return []byte(fmt.Sprintf("/Span <</ActualText <FEFF%s>>> BDC\n%s/%s %s Tf <%s> Tj\n/%s %s Tf EMC",
			unicode, m[4], chosen.name, size, cid, base, size))
	})
}

func preservePageUnicode(ctx *model.Context, pageNr int, page, resources types.Dict, media *types.Rectangle, blocks []codeBlock) error {
	fonts, err := ctx.DereferenceDict(resources["Font"])
	if err != nil || fonts == nil {
		return err
	}
	content, err := ctx.PageContent(page, pageNr)
	if err != nil {
		return err
	}
	var aliases []*unicodeFont
	data := applyActualText(content, fonts, &aliases)
	for _, alias := range aliases {
		if err := alias.install(ctx, fonts); err != nil {
			return err
		}
	}
	data, err = staticCode(ctx, data, fonts, resources, media, blocks)
	if err != nil || bytes.Equal(data, content) {
		return err
	}
	ref, err := makeStream(ctx, data)
	if err == nil {
		page["Contents"] = *ref
	}
	return err
}

func preserveSourceText(input []byte, output string, layout sourceLayout) error {
	ctx, err := api.ReadContext(bytes.NewReader(input), model.NewDefaultConfiguration())
	if err != nil {
		return err
	}
	if err = ctx.EnsurePageCount(); err != nil {
		return err
	}
	if len(layout.Pages) != ctx.PageCount {
		return fmt.Errorf("印刷結果と計測のページ数が一致しません")
	}
	for i := 1; i <= ctx.PageCount; i++ {
		page, _, attrs, err := ctx.PageDict(i, false)
		if err != nil {
			return err
		}
		if err = preservePageUnicode(ctx, i, page, attrs.Resources, attrs.MediaBox, layout.Pages[i-1].Code); err != nil {
			return err
		}
	}
	f, err := os.Create(output)
	if err != nil {
		return err
	}
	err = api.WriteContext(ctx, f)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	return closeErr
}
