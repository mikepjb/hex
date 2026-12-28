package tui

import (
	"fmt"
	"strconv"
	"strings"
)

const (
	ansi_reset             = "\x1b[0m"
	ansi_bold              = "\x1b[1m"
	default_accent_hex     = "#78a9ff"
	chat_margin_cols   int = 1
	sidebar_pad_cols   int = 1
	// diff_bg_blend is how far a diff row's background is pulled from the
	// surface toward the add/remove colour: enough to tell green from red and
	// from the surface, not so much that the token colours on top disappear.
	diff_bg_blend float64 = 0.22
)

type rgbColor struct {
	r uint8
	g uint8
	b uint8
}

var (
	theme_white = rgbColor{0xf2, 0xf4, 0xf8}
	theme_dark  = rgbColor{0x16, 0x16, 0x16}
	theme_grey  = rgbColor{0x9a, 0xa4, 0xb2}
)

type Palette struct {
	Accent       rgbColor
	AccentBright rgbColor
	AccentDim    rgbColor
	Text         rgbColor
	Muted        rgbColor
	Dim          rgbColor
	Surface      rgbColor
	DiffAdd      rgbColor
	DiffRemove   rgbColor
	DiffAddBg    rgbColor
	DiffRemoveBg rgbColor
	Success      rgbColor
	Failure      rgbColor
	// Warning marks context usage past the engine warn threshold; a warm yellow
	// distinct from both the accent and the failure red.
	Warning rgbColor
}

// PaletteFor derives the diff backgrounds from the Surface and the add/remove
// colours instead of pinning them: a hand-picked near-black pair sat too close
// to the surface to read as green and red at all. Blend amounts are low
// (diff_bg_blend) so the row still reads as a tint of the surface, and the
// token colours chroma paints on top stay legible.
func PaletteFor(accent string) Palette {
	base, ok := parseHexRGB(accent)
	if !ok {
		base, _ = parseHexRGB(default_accent_hex)
	}
	diff_add := rgbColor{0x3f, 0xb9, 0x50}
	diff_remove := rgbColor{0xf8, 0x51, 0x49}
	surface := blendRGB(theme_grey, theme_dark, 0.78)
	return Palette{
		Accent:       base,
		AccentBright: blendRGB(base, theme_white, 0.40),
		AccentDim:    blendRGB(base, theme_dark, 0.45),
		Text:         theme_white,
		Muted:        blendRGB(theme_grey, theme_dark, 0.10),
		Dim:          blendRGB(theme_grey, theme_dark, 0.50),
		Surface:      surface,
		DiffAdd:      diff_add,
		DiffRemove:   diff_remove,
		DiffAddBg:    blendRGB(surface, diff_add, diff_bg_blend),
		DiffRemoveBg: blendRGB(surface, diff_remove, diff_bg_blend),
		Success:      diff_add,
		Failure:      diff_remove,
		Warning:      rgbColor{0xe5, 0xc3, 0x51},
	}
}

func parseHexRGB(value string) (rgbColor, bool) {
	trimmed := strings.TrimSpace(value)
	if len(trimmed) == 4 && trimmed[0] == '#' {
		trimmed = "#" + string([]byte{
			trimmed[1], trimmed[1], trimmed[2], trimmed[2], trimmed[3], trimmed[3],
		})
	}
	if len(trimmed) != 7 || trimmed[0] != '#' {
		return rgbColor{}, false
	}
	parsed, err := strconv.ParseUint(trimmed[1:], 16, 32)
	if err != nil {
		return rgbColor{}, false
	}
	return rgbColor{
		r: uint8(parsed >> 16),
		g: uint8(parsed >> 8),
		b: uint8(parsed),
	}, true
}

func blendRGB(source rgbColor, target rgbColor, amount float64) rgbColor {
	clamped := min(1.0, max(0.0, amount))
	return rgbColor{
		r: uint8(float64(source.r) + (float64(target.r)-float64(source.r))*clamped),
		g: uint8(float64(source.g) + (float64(target.g)-float64(source.g))*clamped),
		b: uint8(float64(source.b) + (float64(target.b)-float64(source.b))*clamped),
	}
}

func fgText(color rgbColor, text string) string {
	return fmt.Sprintf("\x1b[38;2;%d;%d;%dm%s%s", color.r, color.g, color.b, text, ansi_reset)
}

func boldFgText(color rgbColor, text string) string {
	return fmt.Sprintf(
		"%s\x1b[38;2;%d;%d;%dm%s%s",
		ansi_bold,
		color.r,
		color.g,
		color.b,
		text,
		ansi_reset,
	)
}

func fgBgText(fg rgbColor, bg rgbColor, text string) string {
	return fmt.Sprintf(
		"\x1b[38;2;%d;%d;%d;48;2;%d;%d;%dm%s%s",
		fg.r, fg.g, fg.b,
		bg.r, bg.g, bg.b,
		text,
		ansi_reset,
	)
}

func bgSeq(bg rgbColor) string {
	return fmt.Sprintf("\x1b[48;2;%d;%d;%dm", bg.r, bg.g, bg.b)
}

func fgSeq(fg rgbColor) string {
	return fmt.Sprintf("\x1b[38;2;%d;%d;%dm", fg.r, fg.g, fg.b)
}
