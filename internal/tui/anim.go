package tui

import (
	"fmt"
	"math"
	"strings"
	"time"
)

const (
	anim_width             int     = 13
	anim_center_col        int     = anim_width / 2
	anim_frame_interval            = 50 * time.Millisecond
	anim_crystal_lit_frame uint64  = 5
	anim_pulse_period      float64 = 24.0
	anim_initial_glyph             = '.'
)

// Spinner labels. Only one of these may be shown, and only while the turn is
// actually doing that thing: see animLabelFor.
const (
	anim_label_thinking = "Thinking"
	anim_label_running  = "Running"
)

var (
	anim_spark_glyphs = []rune{'✦', '✧', '✶', '✷', '✸', '⟡'}
	anim_ember_glyphs = []rune{'˙', '·', '•'}
	anim_dot_glyphs   = []rune{'.', '·'}
)

type animPalette struct {
	core   rgbColor
	bright rgbColor
	spark  rgbColor
	dim    rgbColor
}

type SparkAnim struct {
	frame       uint64
	born_frames uint64
	seed        uint64
	label       string
	palette     animPalette
}

func animPaletteFor(accent string) animPalette {
	base, ok := parseHexRGB(accent)
	if !ok {
		base, _ = parseHexRGB(default_accent_hex)
	}
	return animPalette{
		core:   base,
		bright: blendRGB(base, theme_white, 0.65),
		spark:  blendRGB(base, theme_white, 0.85),
		dim:    blendRGB(base, theme_dark, 0.72),
	}
}

func NewSparkAnim(seed uint64, accent string) *SparkAnim {
	return &SparkAnim{
		seed:    seed,
		label:   "",
		palette: animPaletteFor(accent),
	}
}

func (anim *SparkAnim) Advance() {
	anim.frame++
	anim.born_frames++
}

func (anim *SparkAnim) Reset() {
	anim.born_frames = 0
}

func (anim *SparkAnim) SetLabel(label string) {
	anim.label = label
}

// ToolGlyph renders the single centre crystal for a compact spinner sitting in
// front of a running tool row. A tool row has no room for the full wave, and
// the crystal alone carries the same birth, breath and colour as the turn
// spinner so the two read as one animation language.
func (anim *SparkAnim) ToolGlyph() (rune, rgbColor) {
	if anim.born_frames < anim_crystal_lit_frame {
		return anim.birthCell(anim_center_col)
	}
	phase := math.Mod(
		float64(anim.born_frames-anim_crystal_lit_frame),
		anim_pulse_period,
	)
	return anim.centerCrystal(phase)
}

func (anim *SparkAnim) Render(elapsed time.Duration) string {
	var builder strings.Builder
	for col := range anim_width {
		glyph, color := anim.cell(col)
		builder.WriteString(fgText(color, string(glyph)))
	}
	timer := fgText(anim.palette.dim, formatElapsed(elapsed))
	if anim.label == "" {
		fmt.Fprintf(&builder, "  %s", timer)
	} else {
		label := fgText(anim.palette.bright, anim.label)
		fmt.Fprintf(&builder, "  %s %s", label, timer)
	}
	return builder.String()
}

func (anim *SparkAnim) cell(col int) (rune, rgbColor) {
	if anim.born_frames < anim_crystal_lit_frame {
		return anim.birthCell(col)
	}
	phase := math.Mod(float64(anim.born_frames-anim_crystal_lit_frame), anim_pulse_period)
	if col == anim_center_col {
		return anim.centerCrystal(phase)
	}
	return anim.waveCell(col, phase)
}

func (anim *SparkAnim) birthCell(col int) (rune, rgbColor) {
	if col != anim_center_col {
		return anim_initial_glyph, anim.palette.dim
	}
	progress := float64(anim.born_frames) / float64(anim_crystal_lit_frame)
	color := blendRGB(anim.palette.dim, anim.palette.core, progress)
	switch {
	case anim.born_frames < 2:
		return anim_initial_glyph, color
	case anim.born_frames < 4:
		return '·', color
	default:
		return '◇', color
	}
}

// centerCrystal uses a continuous cosine breath so the middle crystal
// transitions smoothly instead of blinking abruptly on and off.
func (anim *SparkAnim) centerCrystal(phase float64) (rune, rgbColor) {
	breath := 0.5 + 0.5*math.Cos(2.0*math.Pi*phase/anim_pulse_period)
	color := blendRGB(anim.palette.dim, anim.palette.core, 0.35+0.65*breath)
	if breath > 0.55 {
		hi := (breath - 0.55) / 0.45
		color = blendRGB(anim.palette.core, anim.palette.spark, hi*0.85)
	}
	switch {
	case breath > 0.88:
		return '✦', color
	case breath > 0.30:
		return '◆', color
	default:
		return '◇', color
	}
}

func (anim *SparkAnim) waveCell(col int, phase float64) (rune, rgbColor) {
	distance := float64(max(col-anim_center_col, anim_center_col-col))
	radius := (phase / anim_pulse_period) * float64(anim_center_col+3)
	wave := math.Max(0, 1-math.Abs(radius-distance)/1.5)
	wave *= 1 - 0.4*distance/float64(anim_center_col)
	trail := 0.0
	if distance <= radius {
		trail = 0.58 * math.Exp(-(radius-distance)/2.2) *
			(1 - 0.45*distance/float64(anim_center_col))
	}
	intensity := math.Max(wave, trail)
	intensity += 0.08 * math.Sin(float64(anim.frame)*1.3+float64(col)*1.7)
	intensity = min(1.0, max(0.0, intensity))

	random := animHash(anim.seed, anim.frame, col)
	roll := random % 100
	if roll < 4 && distance <= 5 {
		glyph := anim_spark_glyphs[int((random>>8)%uint64(len(anim_spark_glyphs)))]
		return glyph, blendRGB(anim.palette.bright, anim.palette.spark, 0.35)
	}
	if roll < 11 {
		glyph := anim_ember_glyphs[int((random>>8)%uint64(len(anim_ember_glyphs)))]
		return glyph, anim.palette.core
	}
	shimmer := float64(anim.frame)*0.06 + float64(col)/float64(anim_width)
	base := anim.palette.gradient(shimmer)
	switch {
	case intensity < 0.10:
		return '.', anim.palette.dim
	case intensity < 0.28:
		glyph := anim_dot_glyphs[int(random%uint64(len(anim_dot_glyphs)))]
		return glyph, blendRGB(anim.palette.dim, base, 0.55)
	case intensity < 0.50:
		glyph := anim_ember_glyphs[int(random%uint64(len(anim_ember_glyphs)))]
		return glyph, blendRGB(anim.palette.core, base, 0.5+intensity*0.3)
	case intensity < 0.72:
		glyph := animBoltGlyph(anim.frame, col)
		if random%4 == 0 {
			glyph = anim_spark_glyphs[int((random>>8)%uint64(len(anim_spark_glyphs)))]
		}
		return glyph, blendRGB(base, anim.palette.bright, 0.30)
	default:
		glyph := animBoltGlyph(anim.frame, col)
		if random%5 == 0 {
			glyph = anim_spark_glyphs[int((random>>8)%uint64(len(anim_spark_glyphs)))]
		}
		return glyph, blendRGB(base, anim.palette.spark, 0.35+0.25*intensity)
	}
}

func animBoltGlyph(frame uint64, col int) rune {
	distance := col - anim_center_col
	direction := 1
	if distance < 0 {
		distance = -distance
		direction = -1
	}
	slot := (distance + direction + int(frame/2)) % 6
	if slot < 0 {
		slot += 6
	}
	switch slot {
	case 0, 3:
		return '-'
	case 1, 4:
		return '/'
	default:
		return '\\'
	}
}

func (p animPalette) gradient(pos float64) rgbColor {
	pos = math.Mod(pos, 1)
	if pos < 0 {
		pos++
	}
	switch {
	case pos < 0.35:
		return blendRGB(p.core, p.bright, pos/0.35)
	case pos < 0.70:
		return blendRGB(p.bright, p.spark, (pos-0.35)/0.35)
	default:
		return blendRGB(p.spark, p.core, (pos-0.70)/0.30)
	}
}

func animHash(seed uint64, frame uint64, col int) uint64 {
	value := seed ^ (frame+1)*0x9e3779b97f4a7c15 ^ (uint64(col)+1)*0xbf58476d1ce4e5b9
	value ^= value >> 30
	value *= 0xbf58476d1ce4e5b9
	value ^= value >> 27
	value *= 0x94d049bb133111eb
	value ^= value >> 31
	return value
}

func formatElapsed(elapsed time.Duration) string {
	if elapsed < 0 {
		elapsed = 0
	}
	if elapsed < time.Minute {
		return fmt.Sprintf("%.1fs", elapsed.Seconds())
	}
	total_seconds := int(elapsed.Seconds())
	return fmt.Sprintf("%dm%02ds", total_seconds/60, total_seconds%60)
}
