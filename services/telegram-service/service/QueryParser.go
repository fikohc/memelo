package service

import (
	"regexp"
	"slices"
	"strings"

	"github.com/fikohc/memelo/telegram-service/entity"
)

var tagFilterRe = regexp.MustCompile(`(?i)(^|\s)-tag:(\S+)`)

// ParsedQuery is an inline search query split into its filters and text.
type ParsedQuery struct {
	Text string
	// Type is image or video, nil for both.
	Type *string
	// Tags: the meme must have all of them.
	Tags []string
}

// ParseSearchQuery reads the filters of a search query (the text after a
// command prefix):
//   - leading #words, only at the start: #image / #video set the type, any
//     other #name adds a tag; the first word without # ends them, so a later
//     #word is plain text;
//   - -tag:<name> anywhere, any count;
//   - -type:image|video anywhere.
//
// Tags are lowercase and deduped; the rest is the text.
func ParseSearchQuery(query string) ParsedQuery {
	var p ParsedQuery
	setType := func(t string) {
		t = strings.ToLower(t)
		p.Type = &t
	}
	addTag := func(t string) {
		t = strings.ToLower(t)
		if t != "" && !slices.Contains(p.Tags, t) {
			p.Tags = append(p.Tags, t)
		}
	}

	rest := strings.TrimSpace(query)
	for strings.HasPrefix(rest, "#") {
		var word, after string
		if i := strings.IndexAny(rest, " \t\n"); i >= 0 {
			word, after = rest[:i], rest[i:]
		} else {
			word, after = rest, ""
		}
		name := strings.TrimPrefix(word, "#")
		switch strings.ToLower(name) {
		case entity.ResultTypeImage, entity.ResultTypeVideo:
			setType(name)
		default:
			addTag(name)
		}
		rest = strings.TrimSpace(after)
	}

	for _, m := range tagFilterRe.FindAllStringSubmatch(rest, -1) {
		addTag(m[2])
	}
	rest = tagFilterRe.ReplaceAllString(rest, " ")

	if m := typeTagRe.FindStringSubmatch(rest); m != nil {
		setType(m[1])
		rest = typeTagRe.ReplaceAllString(rest, " ")
	}
	p.Text = strings.Join(strings.Fields(rest), " ")
	return p
}
