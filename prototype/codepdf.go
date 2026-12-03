package main

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"

	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/types"
)

type codeChar struct {
	Text        string
	Left, Right float64
}
type visualRow struct {
	Top, Bottom      float64
	Chars            []codeChar
	paint            strings.Builder
	baseline, firstX float64
	seen             bool
}
type codeBlock struct {
	Lines [][]*visualRow
}
type sourceLayout struct {
	Pages []struct{ Code []codeBlock }
}

type affine [6]float64

func (m affine) point(x, y float64) (float64, float64) {
	return m[0]*x + m[2]*y + m[4], m[1]*x + m[3]*y + m[5]
}
func (m affine) concat(n affine) affine {
	x, y := m.point(n[4], n[5])
	return affine{m[0]*n[0] + m[2]*n[1], m[1]*n[0] + m[3]*n[1], m[0]*n[2] + m[2]*n[3], m[1]*n[2] + m[3]*n[3], x, y}
}
func (m affine) inverse() (affine, error) {
	d := m[0]*m[3] - m[1]*m[2]
	if d == 0 {
		return affine{}, fmt.Errorf("singular print matrix")
	}
	return affine{m[3] / d, -m[1] / d, -m[2] / d, m[0] / d, (m[2]*m[5] - m[3]*m[4]) / d, (m[1]*m[4] - m[0]*m[5]) / d}, nil
}
func (m affine) pdf() string {
	return fmt.Sprintf("%.8f %.8f %.8f %.8f %.8f %.8f", m[0], m[1], m[2], m[3], m[4], m[5])
}

const pdfNumber = `[-+]?(?:\d+\.?\d*|\.\d+)`

var paintTokens = regexp.MustCompile(`(?s)\bBT\b.*?\bET\b|\b[qQ]\b|(?:` + pdfNumber + `\s+){6}cm\b|(?:` + pdfNumber + `\s+){3}rg\b|` + pdfNumber + `\s+g\b|/[\w.+-]+\s+gs\b`)
var textMatrix = regexp.MustCompile(`(?:` + pdfNumber + `\s+){6}Tm\b`)

func numbers(op string) affine {
	var m affine
	for i, v := range strings.Fields(op)[:6] {
		m[i], _ = strconv.ParseFloat(v, 64)
	}
	return m
}

type paintState struct {
	matrix     affine
	color, ext string
}
type logicalLine struct {
	rows  []*visualRow
	first bool
}
type replacement struct {
	start, end int
	state      paintState
	line       *logicalLine
	first      bool
}

func copyLines(blocks []codeBlock) []*logicalLine {
	var lines []*logicalLine
	for _, block := range blocks {
		for _, rows := range block.Lines {
			if len(rows) == 0 || len(rows[0].Chars) == 0 {
				continue
			}
			indent := strings.TrimLeftFunc(rows[0].Chars[0].Text, unicode.IsSpace) == ""
			if len(rows) > 1 || indent {
				var inkRows []*visualRow
				for _, row := range rows {
					for _, ch := range row.Chars {
						if strings.TrimSpace(ch.Text) != "" {
							inkRows = append(inkRows, row)
							break
						}
					}
				}
				// Chromium may omit text objects for whitespace-only rows. Keep
				// its native handling of those lines, including their layout.
				if len(inkRows) == len(rows) {
					lines = append(lines, &logicalLine{rows: rows})
				}
			}
		}
	}
	return lines
}

func findCodeRow(lines []*logicalLine, x, top float64) (*logicalLine, *visualRow) {
	for _, line := range lines {
		for _, row := range line.rows {
			if len(row.Chars) == 0 || top < row.Top-1 || top > row.Bottom+1 {
				continue
			}
			// The text matrix specifies the baseline, which falls inside the DOM glyph box.
			if x >= row.Chars[0].Left-2 && x <= row.Chars[len(row.Chars)-1].Right+2 {
				return line, row
			}
		}
	}
	return nil, nil
}

// This is the axis-independent graphics-state subset emitted by the print WebView.
// Preserve complete native text objects (including kerning, color and fallback fonts).
func captureCode(data []byte, lines []*logicalLine, height float64) ([]replacement, error) {
	state := paintState{matrix: affine{1, 0, 0, 1, 0, 0}, color: "0 g"}
	var stack []paintState
	var edits []replacement
	for _, loc := range paintTokens.FindAllIndex(data, -1) {
		op := string(data[loc[0]:loc[1]])
		switch {
		case op == "q":
			stack = append(stack, state)
		case op == "Q":
			if len(stack) == 0 {
				return nil, fmt.Errorf("unbalanced PDF graphics state")
			}
			state = stack[len(stack)-1]
			stack = stack[:len(stack)-1]
		case strings.HasSuffix(op, " cm"):
			state.matrix = state.matrix.concat(numbers(op))
		case strings.HasSuffix(op, " gs"):
			state.ext = op
		case strings.HasPrefix(op, "BT"):
			mat := textMatrix.FindString(op)
			if mat == "" {
				continue
			}
			t := numbers(mat)
			x, y := state.matrix.point(t[4], t[5])
			line, row := findCodeRow(lines, x, height-y)
			if row == nil {
				continue
			}
			if !row.seen {
				row.baseline = y
				row.firstX = x
				row.seen = true
			}
			row.firstX = math.Min(row.firstX, x)
			fmt.Fprintf(&row.paint, "q %s cm %s %s\n%s\nQ\n", state.matrix.pdf(), state.color, state.ext, op)
			edits = append(edits, replacement{loc[0], loc[1], state, line, !line.first})
			line.first = true
		default:
			state.color = op
		}
	}
	for _, line := range lines {
		for _, row := range line.rows {
			if !row.seen {
				return nil, fmt.Errorf("cannot locate printed code at %.2f pt", row.Top)
			}
		}
	}
	return edits, nil
}

func streamRef(ctx *model.Context, data []byte, dict types.Dict) (*types.IndirectRef, error) {
	s, err := ctx.NewStreamDictForBuf(data)
	if err != nil {
		return nil, err
	}
	for k, v := range dict {
		s.Dict[k] = v
	}
	if err = s.Encode(); err != nil {
		return nil, err
	}
	return ctx.IndRefForNewObject(*s)
}

type inkGlyph struct {
	codeChar
	row int
}

func glyphsFor(rows []*visualRow) []inkGlyph {
	var result []inkGlyph
	leading := true
	for n, row := range rows {
		shift := row.firstX - row.Chars[0].Left
		for _, ch := range row.Chars {
			ch.Left += shift
			ch.Right += shift
			// Keep indentation as source characters of the first visible cluster.
			// Viewers otherwise discard whitespace glyphs at the start of a line.
			if leading && len(result) > 0 && result[len(result)-1].row == n {
				last := &result[len(result)-1]
				last.Text += ch.Text
				last.Right = ch.Right
			} else {
				result = append(result, inkGlyph{ch, n})
			}
			if strings.TrimSpace(ch.Text) != "" {
				leading = false
			}
		}
	}
	return result
}

func unicodeHex(s string) string {
	u := utf16.Encode([]rune(s))
	b := make([]byte, 2*len(u))
	for i, c := range u {
		b[2*i] = byte(c >> 8)
		b[2*i+1] = byte(c)
	}
	return hex.EncodeToString(b)
}

func writeLogicalLine(ctx *model.Context, fonts, nativeResources types.Dict, line *logicalLine, media *types.Rectangle, seq *int) (string, error) {
	rows := line.rows
	glyphs := glyphsFor(rows)
	rowForms := types.Dict{}
	for i, row := range rows {
		name := fmt.Sprintf("Row%d", i)
		ref, err := streamRef(ctx, []byte(row.paint.String()), types.Dict{"Type": types.Name("XObject"), "Subtype": types.Name("Form"), "BBox": media.Array(), "Resources": nativeResources})
		if err != nil {
			return "", err
		}
		rowForms[name] = *ref
	}
	firstX := glyphs[0].Left
	last := rows[len(rows)-1]
	baseY := last.baseline
	packed := (glyphs[len(glyphs)-1].Right - firstX) / float64(len(glyphs))
	pen := firstX
	var ops strings.Builder
	fmt.Fprintf(&ops, "BT 1 0 0 1 %.6f %.6f Tm\n", firstX, baseY)
	// A PDF simple font has at most 256 codes. Continue the same text object
	// and its advancing text matrix when a source line needs another subset.
	for begin := 0; begin < len(glyphs); begin += 255 {
		limit := min(begin+255, len(glyphs))
		group := glyphs[begin:limit]
		(*seq)++
		name := fmt.Sprintf("MVCode%d", *seq)
		if fonts[name] != nil {
			return "", fmt.Errorf("duplicate PDF font resource %s", name)
		}
		widths := types.Array{}
		diffs := types.Array{types.Integer(1)}
		procs := types.Dict{}
		entries := map[string]string{}
		var encoded strings.Builder
		left, bottom, right, top := math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)
		for j, g := range group {
			id := fmt.Sprintf("%02X", j+1)
			gn := "g" + id
			row := rows[g.row]
			advance := packed
			if len(rows) == 1 {
				advance = g.Right - pen
			}
			// Adjacent slices of the same native row reproduce its original ink.
			// Use each row's actual baseline; screen and printed fonts may round differently.
			x1, x2 := g.Left, g.Right
			if begin+j == 0 || glyphs[begin+j-1].row != g.row {
				x1 -= 2
			}
			if begin+j+1 < len(glyphs) && glyphs[begin+j+1].row == g.row {
				x2 = glyphs[begin+j+1].Left
			} else {
				x2 += 2
			}
			// Limit the selection box to this row's measured font height;
			// a larger box can capture the start of the preceding source line.
			y1 := media.UR.Y - row.Bottom - .35
			y2 := media.UR.Y - row.Top + .35
			drawing := fmt.Sprintf("%.8f 0 d0\nq 1 0 0 1 %.8f %.8f cm\n%.8f %.8f %.8f %.8f re W n /Row%d Do Q\n", advance, -pen, -baseY, x1, y1, x2-x1, y2-y1, g.row)
			ref, err := makeStream(ctx, []byte(drawing))
			if err != nil {
				return "", err
			}
			procs[gn] = *ref
			widths = append(widths, types.Float(advance))
			diffs = append(diffs, types.Name(gn))
			left = math.Min(left, x1-pen)
			right = math.Max(right, x2-pen)
			bottom = math.Min(bottom, y1-baseY)
			top = math.Max(top, y2-baseY)
			entries[id] = unicodeHex(g.Text)
			encoded.WriteString(id)
			pen += advance
		}
		cmap, err := unicodeMap(ctx, name, "00", "FF", entries)
		if err != nil {
			return "", err
		}
		font := types.Dict{
			"Type": types.Name("Font"), "Subtype": types.Name("Type3"), "Name": types.Name(name),
			"FontMatrix": types.NewNumberArray(1, 0, 0, 1, 0, 0),
			"FontBBox":   types.NewNumberArray(left, bottom, right, top),
			"Encoding":   types.Dict{"Type": types.Name("Encoding"), "Differences": diffs},
			"FirstChar":  types.Integer(1), "LastChar": types.Integer(len(group)), "Widths": widths,
			"CharProcs": procs, "Resources": types.Dict{"XObject": rowForms}, "ToUnicode": *cmap,
		}
		ref, err := ctx.IndRefForNewObject(font)
		if err != nil {
			return "", err
		}
		fonts[name] = *ref
		fmt.Fprintf(&ops, "/%s 1 Tf <%s> Tj\n", name, encoded.String())
	}
	ops.WriteString("ET")
	return ops.String(), nil
}

func staticCode(ctx *model.Context, data []byte, fonts, resources types.Dict, media *types.Rectangle, blocks []codeBlock) ([]byte, error) {
	lines := copyLines(blocks)
	if len(lines) == 0 {
		return data, nil
	}
	edits, err := captureCode(data, lines, media.UR.Y)
	if err != nil {
		return nil, err
	}
	native := types.Dict{"Font": fonts.Clone()}
	for _, key := range []string{"ExtGState", "ColorSpace", "Pattern"} {
		if v := resources[key]; v != nil {
			native[key] = v
		}
	}
	var result bytes.Buffer
	pos, seq := 0, 0
	for _, edit := range edits {
		result.Write(data[pos:edit.start])
		if edit.first {
			text, err := writeLogicalLine(ctx, fonts, native, edit.line, media, &seq)
			if err != nil {
				return nil, err
			}
			inverse, err := edit.state.matrix.inverse()
			if err != nil {
				return nil, err
			}
			fmt.Fprintf(&result, "q %s cm\n%s\nQ\n", inverse.pdf(), text)
		}
		pos = edit.end
	}
	result.Write(data[pos:])
	return result.Bytes(), nil
}
