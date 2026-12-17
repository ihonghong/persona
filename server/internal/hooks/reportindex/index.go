// Package reportindex builds bounded navigation data from successful Markdown writes.
//
//persona:layer library
package reportindex

import (
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
)

const budget = 1024

type section struct {
	Depth      int    `json:"h"`
	Title      string `json:"title"`
	Start      int    `json:"from"`
	End        int    `json:"to"`
	Empty      bool   `json:"empty,omitempty"`
	Unverified bool   `json:"unverified,omitempty"`
}
type number struct {
	Value string `json:"value"`
	Line  int    `json:"line"`
}
type manifest struct {
	Sections   []section `json:"sections"`
	Numbers    []number  `json:"numbers,omitempty"`
	Empty      bool      `json:"empty,omitempty"`
	Unverified bool      `json:"unverified,omitempty"`
	Truncated  bool      `json:"truncated,omitempty"`
}

var numeric = lazyre.New(`[-+]?[0-9]+([.,][0-9]+)*%?`)
var gap = lazyre.New(`(?i)\b(unverified|not verified|todo|tbd)\b|未验证|待验证|未検証`) // i18n-ignore

// Build uses inclusive, one-based line ranges. Keep flags for the whole
// document even when individual sections no longer fit.
func Build(body string) json.RawMessage {
	m := manifest{Sections: []section{}, Empty: true}
	fence := ""
	lineNo := 0
	var current *section
	for raw := range strings.SplitSeq(body, "\n") {
		lineNo++
		line := strings.TrimSpace(raw)
		if current != nil && (fence != "" || strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~")) {
			current.End = lineNo
		}
		if fence != "" {
			if strings.HasPrefix(line, fence) && strings.Trim(line, fence[:1]) == "" {
				fence = ""
			} else if line != "" {
				m.Empty = false
				if current != nil {
					current.Empty = false
				}
			}
			continue
		}
		if strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~") {
			fence = line[:len(line)-len(strings.TrimLeft(line, line[:1]))]
			continue
		}
		prefix, title, ok := strings.Cut(line, " ")
		if ok && (prefix == "##" || prefix == "###" || prefix == "#") {
			current = nil
			if prefix != "#" {
				if len(m.Sections) < 24 {
					title = strings.TrimSpace(title)
					if len(title) > 80 {
						title = strings.ToValidUTF8(title[:80], "") + "…"
						m.Truncated = true
					}
					m.Sections = append(m.Sections, section{Depth: len(prefix), Title: title, Start: lineNo, End: lineNo, Empty: true})
					current = &m.Sections[len(m.Sections)-1]
				} else {
					m.Truncated = true
				}
			}
		} else if line != "" {
			m.Empty = false
			if current != nil {
				current.Empty = false
			}
		}
		if current != nil {
			current.End = lineNo
		}
		if gap.MatchString(line) {
			m.Unverified = true
			if current != nil {
				current.Unverified = true
			}
		}
		if len(m.Numbers) < 6 {
			for _, v := range numeric.FindAllString(line, 6-len(m.Numbers)) {
				if len(v) <= 24 {
					m.Numbers = append(m.Numbers, number{v, lineNo})
				}
			}
		}
	}
	for {
		b, _ := json.Marshal(m)
		if len(b) <= budget {
			return b
		}
		m.Truncated = true
		if len(m.Sections) > 1 {
			m.Sections = m.Sections[:len(m.Sections)-1]
		} else {
			m.Numbers = m.Numbers[:len(m.Numbers)-1]
		}
	}
}
