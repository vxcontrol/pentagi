package provider

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"pentagi/pkg/providers/pconfig"
	"pentagi/pkg/templates"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAgents_FallbackHeuristicDetection_BuildsThePatternTheSamplesShare(t *testing.T) {
	t.Parallel()

	samples := func(values ...string) []templates.PatternSample {
		out := make([]templates.PatternSample, 0, len(values))
		for _, value := range values {
			out = append(out, templates.PatternSample{Value: value})
		}
		return out
	}

	tests := []struct {
		name     string
		samples  []templates.PatternSample
		expected string
	}{
		{"anthropic tool ids", samples(
			"toolu_013wc5CxNCjWGN2rsAR82rJK", "toolu_9ZxY8WvU7tS6rQ5pO4nM3lK2", "toolu_aBcDeFgHiJkLmNoPqRsTuVwX",
		), "toolu_{r:24:b}"},
		{"openai call ids", samples(
			"call_Z8ofZnYOCeOnpu0h2auwOgeR", "call_aBc123XyZ456MnO789PqR012", "call_XyZ9AbC8dEf7GhI6jKl5MnO4",
		), "call_{r:24:b}"},
		{"hex ids", samples(
			"chatcmpl-tool-23c5c0da71854f9bbd8774f7d0113a69",
			"chatcmpl-tool-456789abcdef0123456789abcdef0123",
			"chatcmpl-tool-fedcba9876543210fedcba9876543210",
		), "chatcmpl-tool-{r:32:h}"},
		{"literals between random runs", samples(
			"prefix_1234_abcdefgh_suffix", "prefix_5678_zyxwvuts_suffix", "prefix_9012_qponmlkj_suffix",
		), "prefix_{r:4:d}_{r:8:l}_suffix"},
		{"short ids with no literal part", samples("qGGHVb8Pm", "c9nzLUf4t", "XyZ9AbC8d"), "{r:9:b}"},
		{"digits only", samples("id_1234567890", "id_9876043210", "id_5551235555"), "id_{r:10:d}"},
		{"upper case only", samples("KEY_ABCDEFGH", "KEY_ZYXWVUTS", "KEY_QPONMLKJ"), "KEY_{r:8:u}"},
		{"no samples", samples(), ""},
		{"a single sample shows no random part", samples("test_123abc"), ""},
		{"samples of one value show no random part", samples("id_1", "id_1"), ""},
		{"a sample that only extends another shows no random part", samples("call_1", "call_12"), ""},
		{"a random run longer than the regexp compiles yields nothing", samples(
			"call_"+strings.Repeat("a", 1001), "call_"+strings.Repeat("b", 1001), "call_"+strings.Repeat("c", 1001),
		), ""},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tc.expected, fallbackHeuristicDetection(tc.samples))
		})
	}
}

var toolCallIDSamples = []string{
	"call_e4c64e910ff71f57af659c30",
	"call_0ce95e70ee50a802330bc95e",
	"call_7d19a3f2b6c84e05d1f7a96b",
	"call_a2f05b8e1d3c97648b02ec5d",
	"call_3b86d7c94fa1e25069d3b718",
	"call_96e2c1a05d7b38f4e6a1c02f",
}

func TestAgents_DetermineToolCallIDTemplate_TakesTheDefaultAndCachesNothingWithoutAPattern(t *testing.T) {
	t.Parallel()

	const pattern = "call_{r:24:h}"
	bound := errors.New("the setup calls took too long")
	oneID := toolCallIDSamples[:1]

	for _, tc := range []struct {
		name     string
		ids      []string
		template string
		isProse  bool
		declared string
		cutAfter int
		cause    error
		wantErr  string
	}{
		{name: "the deadline after one answer", ids: toolCallIDSamples, template: pattern, cutAfter: 1, cause: bound},
		{name: "a caller that left after one answer", ids: toolCallIDSamples, template: pattern, cutAfter: 1,
			cause: context.Canceled},
		{name: "the deadline after one answer with a declared template the ids do not fit", ids: toolCallIDSamples,
			template: pattern, declared: "{r:9:x}", cutAfter: 2, cause: bound},
		{name: "the deadline after two answers that agree by chance", ids: toolCallIDSamples, template: pattern,
			cutAfter: 2, cause: bound},
		{name: "the deadline after every collector answered", ids: toolCallIDSamples, template: pattern, cutAfter: 5,
			cause: bound},
		{name: "one id and a detector that does not answer", ids: oneID, wantErr: "do not differ"},
		{name: "one id and a detector whose patterns do not fit it", ids: oneID, template: "call_{r:8:h}",
			wantErr: "do not differ"},
		{name: "one id and a declared template it does not fit", ids: oneID, declared: "{r:9:x}",
			wantErr: "do not differ"},
		{name: "no tool call in any answer", isProse: true, wantErr: "no tool call ID samples collected"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			kind := ProviderType(t.Name())
			t.Cleanup(func() { cacheTemplates.Delete(kind) })
			prompter := templates.NewDefaultPrompter()

			ctx, cut := context.WithCancelCause(t.Context())
			defer cut(nil)
			model := &toolCallIDModel{
				kind: kind, ids: tc.ids, template: tc.template, isProse: tc.isProse, cutAfter: tc.cutAfter,
				cut: func() { cut(tc.cause) },
			}

			got, err := DetermineToolCallIDTemplate(ctx, model, pconfig.OptionsTypeSimple, prompter, tc.declared)

			assert.Equal(t, tc.declared, got)
			if tc.cause != nil {
				assert.ErrorIs(t, err, tc.cause)
			} else {
				assert.ErrorContains(t, err, tc.wantErr)
			}
			_, isCached := cacheTemplates.Load(kind)
			assert.False(t, isCached, "nothing is kept for the next flow of this provider type")

			working := &toolCallIDModel{kind: kind, ids: toolCallIDSamples, template: pattern}
			got, err = DetermineToolCallIDTemplate(t.Context(), working, pconfig.OptionsTypeSimple, prompter, tc.declared)

			require.NoError(t, err)
			assert.Equal(t, pattern, got, "the next detection finds the pattern of the model")
		})
	}
}

func TestAgents_DetermineToolCallIDTemplate_KeepsWhatTheModelAnsweredBeforeTheCut(t *testing.T) {
	t.Parallel()

	refusal := errors.New("API returned unexpected status code: 400: m does not support Function Calling")

	for _, tc := range []struct {
		name         string
		ids          []string
		isProse      bool
		refusal      error
		isSilent     bool
		declared     string
		wantAnswered bool
		wantErr      string
	}{
		{
			name:         "a collector answered in words",
			isProse:      true,
			wantAnswered: true,
			wantErr:      "no tool call ID samples collected",
		},
		{
			name:         "a collector was refused",
			refusal:      refusal,
			wantAnswered: true,
			wantErr:      "does not support Function Calling",
		},
		{
			name:         "the declared template was answered in words",
			isProse:      true,
			declared:     "{r:9:x}",
			wantAnswered: true,
			wantErr:      "no tool call ID samples collected",
		},
		{
			name:         "the declared template was refused",
			refusal:      refusal,
			declared:     "{r:9:x}",
			wantAnswered: true,
			wantErr:      "does not support Function Calling",
		},
		{name: "a collector got an id", ids: toolCallIDSamples, wantErr: "cut short"},
		{
			name:     "the id of the declared template did not fit",
			ids:      toolCallIDSamples,
			declared: "{r:9:x}",
			wantErr:  "all sample collection attempts failed",
		},
		{name: "the model has said nothing", isSilent: true, wantErr: "all sample collection attempts failed"},
		{
			name:     "the model has said nothing to the declared template",
			isSilent: true,
			declared: "{r:9:x}",
			wantErr:  "all sample collection attempts failed",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			kind := ProviderType(t.Name())
			t.Cleanup(func() { cacheTemplates.Delete(kind) })
			model := &toolCallIDModel{
				kind: kind, ids: tc.ids, isProse: tc.isProse, refusal: tc.refusal,
				isSilent: tc.isSilent, isSilentAfterOne: true,
			}
			ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
			defer cancel()

			got, err := DetermineToolCallIDTemplate(ctx, model, pconfig.OptionsTypeSimple, templates.NewDefaultPrompter(), tc.declared)

			assert.Equal(t, tc.declared, got)
			require.ErrorContains(t, err, tc.wantErr)
			assert.Equal(t, tc.wantAnswered, errors.Is(err, ErrModelAnsweredWithoutToolCall), err.Error())
			_, isCached := cacheTemplates.Load(kind)
			assert.False(t, isCached)
		})
	}
}

func TestAgents_DetermineToolCallIDTemplate_CachesThePatternItFinds(t *testing.T) {
	t.Parallel()

	const pattern = "call_{r:24:h}"

	for _, tc := range []struct {
		name        string
		ids         []string
		template    string
		declared    string
		wantAnswers int
	}{
		{name: "the detector submits it", ids: toolCallIDSamples, template: pattern, wantAnswers: 6},
		{name: "the samples show it when the detector does not answer", ids: toolCallIDSamples, wantAnswers: 10},
		{name: "the samples show it when the patterns of the detector do not fit", ids: toolCallIDSamples,
			template: "call_{r:8:h}", wantAnswers: 10},
		{name: "the ids fit the declared template", ids: toolCallIDSamples, declared: pattern, wantAnswers: 1},
		{name: "the detector submits a pattern that fits the one id", ids: toolCallIDSamples[:1], template: pattern,
			wantAnswers: 6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			kind := ProviderType(t.Name())
			t.Cleanup(func() { cacheTemplates.Delete(kind) })
			prompter := templates.NewDefaultPrompter()
			model := &toolCallIDModel{kind: kind, ids: tc.ids, template: tc.template}

			got, err := DetermineToolCallIDTemplate(t.Context(), model, pconfig.OptionsTypeSimple, prompter, tc.declared)

			require.NoError(t, err)
			assert.Equal(t, pattern, got)
			assert.Equal(t, tc.wantAnswers, model.answers())

			next := &toolCallIDModel{kind: kind}
			got, err = DetermineToolCallIDTemplate(t.Context(), next, pconfig.OptionsTypeSimple, prompter, "")

			require.NoError(t, err)
			assert.Equal(t, pattern, got)
			assert.Zero(t, next.answers(), "the next detection asks the model nothing")
		})
	}
}

func TestAgents_DetermineMinimalCharset_PicksTheNarrowestClassOfTheCharacters(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		chars    string
		expected string
	}{
		{"digits", "12345", "d"},
		{"lower case", "abcde", "l"},
		{"upper case", "ABCDE", "u"},
		{"mixed case letters", "aBcDe", "a"},
		{"lower case hex", "01abf", "h"},
		{"upper case hex", "01ABF", "H"},
		{"digits and both cases", "09azAZ", "b"},
		{"digits and lower case beyond hex", "05az", "x"},
		{"digits and upper case beyond hex", "05AZ", "x"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tc.expected, determineMinimalCharset([]byte(tc.chars)))
		})
	}
}

func TestAgents_DetermineCommonCharset_CoversEveryPosition(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		chars    []string
		expected string
	}{
		{"digits at every position", []string{"123", "456", "789"}, "d"},
		{"lower case hex across positions", []string{"abc", "def", "012"}, "h"},
		{"both cases and digits across positions", []string{"aBc", "DeF", "012"}, "b"},
		{"lower case beyond hex", []string{"abc", "xyz"}, "l"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			positions := make([][]byte, 0, len(tc.chars))
			for _, chars := range tc.chars {
				positions = append(positions, []byte(chars))
			}

			assert.Equal(t, tc.expected, determineCommonCharset(positions))
		})
	}
}
