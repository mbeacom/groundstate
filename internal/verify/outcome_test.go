package verify

import "testing"

func TestExitCode(t *testing.T) {
	tests := []struct {
		name string
		in   []Outcome
		want int
	}{
		{"all verified", []Outcome{OutcomeVerified, OutcomeVerified}, ExitOK},
		{"one failed", []Outcome{OutcomeVerified, OutcomeFailed}, ExitFailed},
		{"one blocked", []Outcome{OutcomeVerified, OutcomeBlocked}, ExitBlocked},
		{"failed outranks blocked", []Outcome{OutcomeBlocked, OutcomeFailed}, ExitFailed},
		{"nothing selected is not success", nil, ExitToolError},
		{"unknown outcome fails closed", []Outcome{"weird"}, ExitFailed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ExitCode(tt.in); got != tt.want {
				t.Fatalf("ExitCode(%v) = %d, want %d", tt.in, got, tt.want)
			}
		})
	}
}

func TestOutcomeFor(t *testing.T) {
	tests := []struct {
		c    Classification
		want Outcome
	}{
		{Clean, OutcomeVerified},
		{ImportOnly, OutcomeFailed},
		{Dirty, OutcomeFailed},
		{Classification("unknown"), OutcomeFailed},
	}
	for _, tt := range tests {
		if got, _ := OutcomeFor(Result{Classification: tt.c}); got != tt.want {
			t.Errorf("OutcomeFor(%q) = %q, want %q", tt.c, got, tt.want)
		}
	}
}
