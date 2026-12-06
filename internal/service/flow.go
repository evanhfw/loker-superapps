package service

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Phases of an application, in board order. Preparing means no current step.
const (
	PhasePreparing = "preparing"
	PhaseApplied   = "applied"
	PhaseTest      = "test"
	PhaseInterview = "interview"
	PhaseOffer     = "offer"
)

var phases = []string{PhasePreparing, PhaseApplied, PhaseTest, PhaseInterview, PhaseOffer}

// phaseLabels name the generic step inserted for a phase that has none (STAGES in web/index.html).
var phaseLabels = map[string]string{PhaseApplied: "Melamar", PhaseTest: "Tes", PhaseInterview: "Interview", PhaseOffer: "Offer"}

func phaseIndex(p string) int { return slices.Index(phases, p) }

var (
	interviewStage = regexp.MustCompile(`(?i)wawancara|interview`)
	testStage      = regexp.MustCompile(`(?i)tes|test|psiko|dinamika|bahasa|assessment`)
	offerStage     = regexp.MustCompile(`(?i)kesehatan|mcu|penawaran|offer|perjanjian|onboard|kontrak`)
)

// GuessPhase is the port of guessPhase in web/index.html.
func GuessPhase(label string) string {
	switch {
	case interviewStage.MatchString(label):
		return PhaseInterview
	case testStage.MatchString(label):
		return PhaseTest
	case offerStage.MatchString(label):
		return PhaseOffer
	}
	return PhaseApplied
}

// StepSpec is a step not yet stored.
type StepSpec struct{ Label, Phase string }

// FlowToSteps is the port of flowToSteps: "a, b, c" to steps whose phase never goes
// backwards (a "tes tertulis" after an interview stays in interview).
func FlowToSteps(flow string) []StepSpec {
	var out []StepSpec
	prev := phaseIndex(PhaseApplied)
	for _, label := range strings.Split(flow, ",") {
		if label = strings.TrimSpace(label); label == "" {
			continue
		}
		prev = max(prev, phaseIndex(GuessPhase(label)))
		r, n := utf8.DecodeRuneInString(label)
		out = append(out, StepSpec{string(unicode.ToUpper(r)) + label[n:], phases[prev]})
	}
	return out
}
