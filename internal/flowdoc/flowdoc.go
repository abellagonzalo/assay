// Package flowdoc reads the structure of a flow's module docstring: its
// goal, the first paragraph, then any prose, then optional sections, each
// a paragraph that opens with one of the headings Requirement,
// Pre-conditions, Test data or Notes and a colon.
package flowdoc

import (
	"regexp"
	"strings"
)

// The section headings, in the order a report gives them.
const (
	Requirement   = "Requirement"
	Preconditions = "Pre-conditions"
	TestData      = "Test data"
	Notes         = "Notes"
)

// Headings are the section headings, in order.
var Headings = []string{Requirement, Preconditions, TestData, Notes}

// Section is what a docstring holds under one heading: text, or "- "
// items when it has any.
type Section struct {
	Text  string
	Items []string
}

// Doc is a parsed docstring.
type Doc struct {
	// Goal is the first paragraph, its lines joined.
	Goal string
	// Prose are the paragraphs between the goal and the first section.
	Prose []string
	// Sections holds each heading the docstring gives.
	Sections map[string]Section
}

// Unknown is a paragraph that opens with a Word: heading that is not one
// of the Headings. Line counts from 0 within the docstring and Col from 1.
type Unknown struct {
	Heading   string
	Line, Col int
}

// heading matches a line that opens with one or two words and a colon.
var heading = regexp.MustCompile(`^([A-Za-z][A-Za-z-]*(?: [A-Za-z][A-Za-z-]*)?):(?:\s+(.*))?$`)

// known gives the heading a trimmed line opens with, and the text after
// its colon, when the heading is one of Headings.
func known(line string) (h, rest string, ok bool) {
	m := heading.FindStringSubmatch(line)
	if m == nil {
		return "", "", false
	}
	for _, k := range Headings {
		if m[1] == k {
			return k, strings.TrimSpace(m[2]), true
		}
	}
	return m[1], "", false
}

// Parse reads s, a module docstring as the flow's source gives it, and
// gives its structure and the paragraphs headed by an unknown heading.
// A known heading opens a section at the start of any line; an unknown
// one is reported only at the start of a paragraph after the goal, and
// its paragraph is read as part of what precedes it.
func Parse(s string) (Doc, []Unknown) {
	d := Doc{Sections: map[string]Section{}}
	var unknown []Unknown
	lines := strings.Split(s, "\n")
	var para []string // the current prose paragraph
	var body []string // the lines of the current section
	section := ""     // the current section's heading, or ""
	goalDone := false // whether the goal has been read
	paraStart := true // whether the next non-blank line opens a paragraph
	flushPara := func() {
		if len(para) == 0 {
			return
		}
		p := strings.Join(para, " ")
		para = nil
		if !goalDone {
			d.Goal, goalDone = p, true
		} else {
			d.Prose = append(d.Prose, p)
		}
	}
	flushSection := func() {
		if section == "" {
			return
		}
		got := d.Sections[section]
		add := sectionOf(body)
		if got.Text != "" && add.Text != "" {
			got.Text += "\n\n" + add.Text
		} else if add.Text != "" {
			got.Text = add.Text
		}
		got.Items = append(got.Items, add.Items...)
		d.Sections[section] = got
		section, body = "", nil
	}
	for i, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" {
			if section != "" {
				body = append(body, "")
			}
			flushPara()
			paraStart = true
			continue
		}
		opens := paraStart
		paraStart = false
		// The docstring's first line is always the goal's.
		if goalDone || len(para) > 0 {
			h, rest, ok := known(line)
			switch {
			case ok:
				flushPara()
				flushSection()
				section = h
				if rest != "" {
					body = append(body, rest)
				}
				continue
			// The first paragraph under a bare heading is its body.
			case h != "" && opens && !(section != "" && bodyEmpty(body)):
				unknown = append(unknown, Unknown{Heading: h, Line: i, Col: len(raw) - len(strings.TrimLeft(raw, " \t")) + 1})
			}
		}
		if section != "" {
			body = append(body, line)
		} else {
			para = append(para, line)
		}
	}
	flushPara()
	flushSection()
	return d, unknown
}

// bodyEmpty says whether a section's lines so far are all blank.
func bodyEmpty(lines []string) bool {
	for _, l := range lines {
		if l != "" {
			return false
		}
	}
	return true
}

// sectionOf reads a section's lines: "- " items, a line that continues one
// joined to it, or else text whose paragraphs keep their blank lines.
func sectionOf(lines []string) Section {
	var s Section
	hasItems := false
	for _, l := range lines {
		if strings.HasPrefix(l, "- ") {
			hasItems = true
			break
		}
	}
	if hasItems {
		for _, l := range lines {
			switch {
			case strings.HasPrefix(l, "- "):
				s.Items = append(s.Items, strings.TrimSpace(l[2:]))
			case l == "":
			case len(s.Items) > 0:
				s.Items[len(s.Items)-1] += " " + l
			default:
				s.Items = append(s.Items, l)
			}
		}
		return s
	}
	var paras []string
	var cur []string
	for _, l := range append(lines, "") {
		if l == "" {
			if len(cur) > 0 {
				paras = append(paras, strings.Join(cur, " "))
				cur = nil
			}
			continue
		}
		cur = append(cur, l)
	}
	s.Text = strings.Join(paras, "\n\n")
	return s
}
