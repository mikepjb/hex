package tui

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	ansi_reset             = "\x1b[0m"
	ansi_bold              = "\x1b[1m"
	default_accent_hex     = "#78a9ff"
	chat_margin_cols   int = 1
	sidebar_pad_cols   int = 1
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
	PulseLow     rgbColor
	PulseHigh    rgbColor
}

func PaletteFor(accent string) Palette {
	base, ok := parseHexRGB(accent)
	if !ok {
		base, _ = parseHexRGB(default_accent_hex)
	}
	return Palette{
		Accent:       base,
		AccentBright: blendRGB(base, theme_white, 0.40),
		AccentDim:    blendRGB(base, theme_dark, 0.45),
		Text:         theme_white,
		Muted:        blendRGB(theme_grey, theme_dark, 0.10),
		Dim:          blendRGB(theme_grey, theme_dark, 0.50),
		Surface:      blendRGB(theme_grey, theme_dark, 0.78),
		DiffAdd:      rgbColor{0x3f, 0xb9, 0x50},
		DiffRemove:   rgbColor{0xf8, 0x51, 0x49},
		DiffAddBg:    rgbColor{0x30, 0x3a, 0x30},
		DiffRemoveBg: rgbColor{0x3a, 0x30, 0x30},
		Success:      rgbColor{0x3f, 0xb9, 0x50},
		Failure:      rgbColor{0xf8, 0x51, 0x49},
		PulseLow:     rgbColor{0x2b, 0x5d, 0xb8},
		PulseHigh:    rgbColor{0x79, 0xc0, 0xff},
	}
}

func (p Palette) ToolPulseColor(frame uint64) rgbColor {
	wave := 0.5 + 0.5*math.Sin(float64(frame)*0.35)
	return blendRGB(p.PulseLow, p.PulseHigh, wave)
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

func visibleWidth(text string) int {
	width := 0
	in_escape := false
	for index := 0; index < len(text); {
		if text[index] == '\x1b' {
			in_escape = true
			index++
			continue
		}
		if in_escape {
			if (text[index] >= 'a' && text[index] <= 'z') ||
				(text[index] >= 'A' && text[index] <= 'Z') {
				in_escape = false
			}
			index++
			continue
		}
		_, size := utf8.DecodeRuneInString(text[index:])
		width++
		index += size
	}
	return width
}

func truncatePlain(text string, max_cols int) string {
	if max_cols <= 0 {
		return ""
	}
	runes := []rune(strings.ReplaceAll(strings.ReplaceAll(text, "\r", " "), "\n", " "))
	if len(runes) <= max_cols {
		return string(runes)
	}
	if max_cols <= 1 {
		return "…"
	}
	return string(runes[:max_cols-1]) + "…"
}

func fitVisible(line string, width int) string {
	if width <= 0 {
		return ""
	}
	cur := visibleWidth(line)
	if cur < width {
		return line + strings.Repeat(" ", width-cur)
	}
	if cur == width {
		return line
	}
	var builder strings.Builder
	seen := 0
	in_escape := false
	for index := 0; index < len(line); {
		if line[index] == '\x1b' {
			in_escape = true
			builder.WriteByte(line[index])
			index++
			continue
		}
		if in_escape {
			builder.WriteByte(line[index])
			if (line[index] >= 'a' && line[index] <= 'z') ||
				(line[index] >= 'A' && line[index] <= 'Z') {
				in_escape = false
			}
			index++
			continue
		}
		r, size := utf8.DecodeRuneInString(line[index:])
		if seen >= width {
			break
		}
		builder.WriteRune(r)
		seen++
		index += size
	}
	builder.WriteString(ansi_reset)
	return builder.String()
}
