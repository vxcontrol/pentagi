package providers

import (
	"regexp"
	"strings"
)

const (
	flowTitleLength = 20
	taskTitleLength = 150
)

const titleSpan = `[\p{L}\p{N}](?:[^*]*[^*\s\p{L}\p{N}]\*+)*(?:[^*]*[^*\s])?`

var (
	titleWrappers = []struct{ wrapper, closer *regexp.Regexp }{
		{
			regexp.MustCompile(`^\*\*\*([^\s*](?:.*\S)?)\*\*\*$`),
			regexp.MustCompile(`[^\s*]\*\*\*(?:[\s,.;:!?]|$)`),
		},
		{
			regexp.MustCompile(`^\*\*([^\s*](?:.*\S)?)\*\*$`),
			regexp.MustCompile(`[^\s*]\*\*(?:[\s,.;:!?]|$)`),
		},
		{
			regexp.MustCompile(`^\*([\p{L}\p{N}](?:.*\S)?)\*$`),
			regexp.MustCompile(`[\p{L}\p{N}]\*(?:[\s,.;:!?]|$)`),
		},
	}
	titleEmphasis = regexp.MustCompile(
		`(^|\s)(?:\*\*\*(` + titleSpan + `)\*\*\*|\*\*(` + titleSpan + `)\*\*|\*(` + titleSpan + `)\*)`,
	)
	titleControlToken = regexp.MustCompile(`<\|[^|<>\s]{1,64}\|>`)
)

func normalizeTitle(answer string) string {
	title := strings.Join(strings.Fields(titleControlToken.ReplaceAllString(answer, " ")), " ")
	for _, w := range titleWrappers {
		if m := w.wrapper.FindStringSubmatch(title); m != nil {
			if !w.closer.MatchString(m[1]) {
				title = m[1]
			}
			break
		}
	}
	return titleEmphasis.ReplaceAllString(title, "$1$2$3$4")
}

func titleFromInput(input string, limit int) string {
	var line string
	for candidate := range strings.Lines(input) {
		if line = strings.Join(strings.Fields(candidate), " "); line != "" {
			break
		}
	}
	runes := []rune(line)
	if len(runes) <= limit {
		return line
	}
	cut := string(runes[:limit-1])
	if space := strings.LastIndex(cut, " "); space > 0 {
		cut = cut[:space]
	}
	return strings.TrimRight(cut, " ,.;:-") + "…"
}
