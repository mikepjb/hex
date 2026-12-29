package tui

import (
	"strconv"
	"strings"
)

const (
	ansi_reset             = "\x1b[0m"
	ansi_bold              = "\x1b[1m"
	default_accent_hex     = "#78a9ff"
	chat_margin_cols   int = 1
	sidebar_pad_cols   int = 1
	// diff_add_hex and diff_remove_hex are the Carbonfox green and red from
	// this machine's terminal theme (ghostty Carbonfox / the flow vim colours,
	// as vendored in ~/src/shell/config: pi/themes/carbonfox.json). They
	// replace a brighter GitHub-flavoured pair that read as neon on the
	// near-black surface.
	diff_add_hex    = "#25be6a"
	diff_remove_hex = "#ee5396"
	// The diff row backgrounds start from the theme's own tinted surfaces
	// rather than from a blend of the foreground colour: the same green and red
	// at text strength is too hot to sit behind text, and the previous blend
	// produced a background lighter than the surface it sat on.
	diff_add_bg_hex    = "#1c3024"
	diff_remove_bg_hex = "#38202c"
	// diff_bg_blend is how far a diff row's background is pulled from the tint
	// toward the palette's surface, so the row still carries the palette's hue
	// and the token colours painted on top stay legible.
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

// PaletteFor builds the palette from the accent, the Carbonfox surface and the
// theme's green/red. The diff backgrounds are the theme's own tinted surfaces
// (diff_add_bg_hex / diff_remove_bg_hex) pulled toward the palette's surface by
// diff_bg_blend: a hand-picked near-black pair sat too close to the surface to
// read as green and red at all, and a blend of the foreground colour into the
// surface came out brighter than the surface it sat on. Blending from the tint
// keeps the row a shade of the palette while the token colours chroma paints on
// top stay legible.
func PaletteFor(accent string) Palette {
	base, ok := parseHexRGB(accent)
	if !ok {
		base, _ = parseHexRGB(default_accent_hex)
	}
	diff_add, ok_add := parseHexRGB(diff_add_hex)
	if !ok_add {
		diff_add = rgbColor{0x3f, 0xb9, 0x50}
	}
	diff_remove, ok_remove := parseHexRGB(diff_remove_hex)
	if !ok_remove {
		diff_remove = rgbColor{0xf8, 0x51, 0x49}
	}
	surface := blendRGB(theme_grey, theme_dark, 0.78)
	add_bg, ok_add_bg := parseHexRGB(diff_add_bg_hex)
	if !ok_add_bg {
		add_bg = blendRGB(surface, diff_add, diff_bg_blend)
	}
	remove_bg, ok_remove_bg := parseHexRGB(diff_remove_bg_hex)
	if !ok_remove_bg {
		remove_bg = blendRGB(surface, diff_remove, diff_bg_blend)
	}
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
		DiffAddBg:    blendRGB(add_bg, surface, diff_bg_blend),
		DiffRemoveBg: blendRGB(remove_bg, surface, diff_bg_blend),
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
	var builder strings.Builder
	builder.Grow(len(text) + len(ansi_fg_prefix) + len(ansi_reset) + 12)
	builder.WriteString(ansi_fg_prefix)
	writeColor(&builder, color)
	builder.WriteByte('m')
	builder.WriteString(text)
	builder.WriteString(ansi_reset)
	return builder.String()
}

func boldFgText(color rgbColor, text string) string {
	var builder strings.Builder
	builder.Grow(len(text) + len(ansi_bold) + len(ansi_fg_prefix) + len(ansi_reset) + 12)
	builder.WriteString(ansi_bold)
	builder.WriteString(ansi_fg_prefix)
	writeColor(&builder, color)
	builder.WriteByte('m')
	builder.WriteString(text)
	builder.WriteString(ansi_reset)
	return builder.String()
}

func fgBgText(fg rgbColor, bg rgbColor, text string) string {
	var builder strings.Builder
	builder.Grow(len(text) + len(ansi_fg_prefix) + len(ansi_bg_prefix) + len(ansi_reset) + 24)
	builder.WriteString(ansi_fg_prefix)
	writeColor(&builder, fg)
	builder.WriteString(ansi_bg_prefix)
	writeColor(&builder, bg)
	builder.WriteByte('m')
	builder.WriteString(text)
	builder.WriteString(ansi_reset)
	return builder.String()
}

func bgSeq(bg rgbColor) string {
	var builder strings.Builder
	builder.Grow(len(ansi_bg_only_prefix) + 12)
	builder.WriteString(ansi_bg_only_prefix)
	writeColor(&builder, bg)
	builder.WriteByte('m')
	return builder.String()
}

func fgSeq(fg rgbColor) string {
	var builder strings.Builder
	builder.Grow(len(ansi_fg_prefix) + 12)
	builder.WriteString(ansi_fg_prefix)
	writeColor(&builder, fg)
	builder.WriteByte('m')
	return builder.String()
}

// The escape prefixes every colour builder starts with, split so the digits
// can be appended without a format string.
const (
	ansi_fg_prefix      = "\x1b[38;2;"
	ansi_bg_prefix      = ";48;2;"
	ansi_bg_only_prefix = "\x1b[48;2;"
)

// writeColor appends one 24-bit colour as decimal components. fmt.Sprintf was
// 391 ns against 153 ns here, and every styled run on every row of every frame
// goes through one of these builders, so the format string was a measurable
// share of a frame - most of it the reflection Sprintf does to reach %d.
func writeColor(builder *strings.Builder, color rgbColor) {
	builder.WriteString(strconv.Itoa(int(color.r)))
	builder.WriteByte(';')
	builder.WriteString(strconv.Itoa(int(color.g)))
	builder.WriteByte(';')
	builder.WriteString(strconv.Itoa(int(color.b)))
}
