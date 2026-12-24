package tui

import "unicode/utf8"

type Composer struct {
	runes  []rune
	cursor int
}

func (c *Composer) Value() string {
	return string(c.runes)
}

func (c *Composer) Cursor() int {
	return c.cursor
}

func (c *Composer) Runes() []rune {
	return c.runes
}

func (c *Composer) ReplaceRange(start int, end int, replacement string) {
	start = max(0, min(start, len(c.runes)))
	end = max(start, min(end, len(c.runes)))
	rep := []rune(replacement)
	updated := make([]rune, 0, start+len(rep)+(len(c.runes)-end))
	updated = append(updated, c.runes[:start]...)
	updated = append(updated, rep...)
	updated = append(updated, c.runes[end:]...)
	c.runes = updated
	c.cursor = start + len(rep)
}

func (c *Composer) Reset() {
	c.runes = nil
	c.cursor = 0
}

func (c *Composer) Insert(r rune) {
	if r < 32 && r != '\n' {
		return
	}
	c.runes = append(c.runes, 0)
	copy(c.runes[c.cursor+1:], c.runes[c.cursor:])
	c.runes[c.cursor] = r
	c.cursor++
}

func (c *Composer) InsertString(text string) {
	for index := 0; index < len(text); {
		r, size := utf8.DecodeRuneInString(text[index:])
		c.Insert(r)
		index += size
	}
}

func (c *Composer) Backspace() {
	if c.cursor == 0 {
		return
	}
	copy(c.runes[c.cursor-1:], c.runes[c.cursor:])
	c.runes = c.runes[:len(c.runes)-1]
	c.cursor--
}

func (c *Composer) Delete() {
	if c.cursor >= len(c.runes) {
		return
	}
	copy(c.runes[c.cursor:], c.runes[c.cursor+1:])
	c.runes = c.runes[:len(c.runes)-1]
}

func (c *Composer) MoveLeft() {
	if c.cursor > 0 {
		c.cursor--
	}
}

func (c *Composer) MoveRight() {
	if c.cursor < len(c.runes) {
		c.cursor++
	}
}

func (c *Composer) MoveLineStart() {
	for c.cursor > 0 && c.runes[c.cursor-1] != '\n' {
		c.cursor--
	}
}

func (c *Composer) MoveLineEnd() {
	for c.cursor < len(c.runes) && c.runes[c.cursor] != '\n' {
		c.cursor++
	}
}

func (c *Composer) Lines() []string {
	if len(c.runes) == 0 {
		return []string{""}
	}
	var lines []string
	start := 0
	for idx, r := range c.runes {
		if r == '\n' {
			lines = append(lines, string(c.runes[start:idx]))
			start = idx + 1
		}
	}
	lines = append(lines, string(c.runes[start:]))
	return lines
}

func (c *Composer) CursorLineCol() (int, int) {
	line := 0
	col := 0
	for idx := 0; idx < c.cursor && idx < len(c.runes); idx++ {
		if c.runes[idx] == '\n' {
			line++
			col = 0
		} else {
			col++
		}
	}
	return line, col
}

func (c *Composer) ClearLine() {
	c.runes = nil
	c.cursor = 0
}
