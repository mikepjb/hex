package tui

import (
	"github.com/alecthomas/chroma/v2"
)

// The code-highlight palette, built from the same Carbonfox colours the rest of
// the TUI is derived from, and mapped the way this machine's own terminal theme
// maps them (comment to the comment grey, keyword to purple, function to blue,
// variable to cyan, string to green, number to bright teal, type to teal,
// operator to bright purple). Chroma's "monokai" style was the default before,
// which is a different palette entirely: its yellow strings and pink operators
// sat on the Carbonfox surface as foreign colours.
const (
	code_comment_hex  = "#7b7c7e"
	code_text_hex     = "#dfdfe0"
	code_keyword_hex  = "#be95ff"
	code_operator_hex = "#c8a5ff"
	code_function_hex = "#78a9ff"
	code_variable_hex = "#33b1ff"
	code_string_hex   = "#25be6a"
	code_number_hex   = "#2dc7c4"
	code_type_hex     = "#08bdba"
	code_error_hex    = "#ee5396"
)

// code_style is the chroma style for fenced code blocks and diff rows. It is
// built once at init: a chroma.Style is immutable after Build, and both
// renderers read it on every row they draw.
var code_style = chroma.MustNewStyle("carbonfox", chroma.StyleEntries{
	chroma.Comment:             code_comment_hex + " italic",
	chroma.CommentSingle:       code_comment_hex + " italic",
	chroma.CommentMultiline:    code_comment_hex + " italic",
	chroma.CommentPreproc:      code_function_hex,
	chroma.Keyword:             code_keyword_hex,
	chroma.KeywordNamespace:    code_operator_hex,
	chroma.KeywordType:         code_type_hex,
	chroma.Operator:            code_operator_hex,
	chroma.Punctuation:         code_text_hex,
	chroma.Name:                code_text_hex,
	chroma.NameFunction:        code_function_hex,
	chroma.NameClass:           code_type_hex,
	chroma.NameBuiltin:         code_variable_hex,
	chroma.NameVariable:        code_variable_hex,
	chroma.NameConstant:        code_number_hex,
	chroma.NameAttribute:       code_function_hex,
	chroma.NameTag:             code_keyword_hex,
	chroma.LiteralString:       code_string_hex,
	chroma.LiteralStringEscape: code_number_hex,
	chroma.LiteralNumber:       code_number_hex,
	chroma.Error:               code_error_hex,
	chroma.GenericDeleted:      code_error_hex,
	chroma.GenericInserted:     code_string_hex,
	chroma.GenericHeading:      code_function_hex,
	chroma.GenericSubheading:   code_comment_hex,
	chroma.GenericEmph:         "italic",
	chroma.GenericStrong:       "bold",
	chroma.Text:                code_text_hex,
})
