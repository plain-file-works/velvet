package tui

import (
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	extast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/text"
)

var chatMarkdown = goldmark.New(goldmark.WithExtensions(extension.Table))

// markdownReply renders cleaned assistant text at the available width inside the message margin.
// Goldmark accepts incomplete fences, so partial responses follow the same path as saved ones.
func markdownReply(source string, width int) string {
	data := []byte(source)
	document := chatMarkdown.Parser().Parse(text.NewReader(data))
	var blocks []string
	for n := document.FirstChild(); n != nil; n = n.NextSibling() {
		blocks = append(blocks, markdownBlock(n, data, width))
	}
	return strings.Join(blocks, "\n\n")
}

// markdownBlock lays out nested content before adding the parent margin. This gives list
// items a hanging indent and preserves the relative indentation of literal code lines.
func markdownBlock(n ast.Node, data []byte, width int) string {
	width = max(1, width)
	switch v := n.(type) {
	case *extast.Table:
		return markdownTable(v, data, width)
	case *ast.List:
		var items []string
		number := v.Start
		for item := n.FirstChild(); item != nil; item = item.NextSibling() {
			marker := "- "
			if v.IsOrdered() {
				marker = strconv.Itoa(number) + string(v.Marker) + " "
				number++
			}
			body := markdownBlock(item, data, width-len(marker))
			items = append(items, marker+strings.ReplaceAll(body, "\n", "\n"+strings.Repeat(" ", len(marker))))
		}
		sep := "\n"
		if !v.IsTight {
			sep = "\n\n"
		}
		return strings.Join(items, sep)
	case *ast.ListItem, *ast.Blockquote:
		margin := ""
		if _, ok := n.(*ast.Blockquote); ok {
			margin = "│ "
		}
		var body strings.Builder
		for child := n.FirstChild(); child != nil; child = child.NextSibling() {
			if child != n.FirstChild() {
				body.WriteByte('\n')
				if child.HasBlankPreviousLines() {
					body.WriteByte('\n')
				}
			}
			body.WriteString(markdownBlock(child, data, width-ansi.StringWidth(margin)))
		}
		return margin + strings.ReplaceAll(body.String(), "\n", "\n"+margin)
	case *ast.CodeBlock, *ast.FencedCodeBlock:
		code := strings.TrimSuffix(string(n.Lines().Value(data)), "\n")
		code = ansi.Hardwrap(code, max(1, width-2), true)
		return "  " + strings.ReplaceAll(code, "\n", "\n  ")
	case *ast.ThematicBreak:
		return "───"
	case *ast.HTMLBlock:
		return ansi.Hardwrap(string(v.Text(data)), width, true)
	}
	style := lipgloss.NewStyle()
	if _, ok := n.(*ast.Heading); ok {
		style = style.Bold(true)
	}
	return ansi.Wrap(markdownInline(n, data, style), width, "")
}

// markdownInline passes styles down the tree so nested emphasis and code can coexist.
// Link destinations remain visible on terminals without known hyperlink support.
func markdownInline(n ast.Node, data []byte, style lipgloss.Style) string {
	switch v := n.(type) {
	case *ast.Text:
		s := style.Render(string(v.Value(data)))
		if v.SoftLineBreak() || v.HardLineBreak() {
			s += "\n"
		}
		return s
	case *ast.String:
		return style.Render(string(v.Value))
	case *ast.AutoLink:
		return style.Underline(true).Render(string(v.Label(data)))
	case *ast.RawHTML:
		return style.Render(string(v.Segments.Value(data)))
	case *ast.Emphasis:
		if v.Level == 2 {
			style = style.Bold(true)
		} else {
			style = style.Italic(true)
		}
	case *ast.CodeSpan:
		style = style.Foreground(lipgloss.Color("6"))
	}
	var b strings.Builder
	for child := n.FirstChild(); child != nil; child = child.NextSibling() {
		b.WriteString(markdownInline(child, data, style))
	}
	label := b.String()
	switch v := n.(type) {
	case *ast.Link:
		dest := string(v.Destination)
		u, err := url.Parse(dest)
		// Only emit terminal hyperlinks for web URLs on known supporting terminals.
		if err == nil && u.Host != "" && (u.Scheme == "https" || u.Scheme == "http") && terminalWebLinks {
			return "\x1b]8;;" + dest + "\x1b\\" + label + "\x1b]8;;\x1b\\"
		}
		if ansi.Strip(label) != dest {
			return label + " (" + dest + ")"
		}
	case *ast.Image:
		return label + " (" + string(v.Destination) + ")"
	}
	return label
}

// GNOME Terminal reports its VTE version; OSC 8 hyperlinks arrived in VTE 0.50.
var terminalWebLinks = func() bool {
	vte, _ := strconv.Atoi(os.Getenv("VTE_VERSION"))
	return vte >= 5000 || os.Getenv("TERM") == "xterm-kitty" || os.Getenv("TERM_PROGRAM") == "iTerm.app"
}()
