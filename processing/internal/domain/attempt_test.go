package domain

import (
	"errors"
	"math"
	"testing"
	"time"
	"uuid"
)

func TestAttemptIdentity(t *testing.T) {
	t.Parallel()
	a := Attempt{
		RunID:  uuid.New(),
		Number: 1,
		Token:  uuid.New(),
		Phase:  PhaseExtract,
		Execution: Execution{
			JobID:       1,
			Attempt:     1,
			AttemptedAt: time.Now().UTC(),
		},
	}
	if err := a.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		change func(*Attempt)
	}{
		{
			name:   "token",
			change: func(x *Attempt) { x.Token = uuid.Nil() },
		},
		{
			name:   "number",
			change: func(x *Attempt) { x.Number = 0 },
		},
		{
			name:   "phase",
			change: func(x *Attempt) { x.Phase = "ocr" },
		},
		{
			name:   "job",
			change: func(x *Attempt) { x.Execution.JobID = 0 },
		},
		{
			name:   "native attempt",
			change: func(x *Attempt) { x.Execution.Attempt = 0 },
		},
		{
			name:   "timestamp",
			change: func(x *Attempt) { x.Execution.AttemptedAt = time.Time{} },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := a
			tc.change(&b)
			if !errors.Is(b.Validate(), ErrInvalidAttempt) {
				t.Fatal("invalid attempt accepted")
			}
		})
	}
	b := a
	b.Execution.AttemptedAt = b.Execution.AttemptedAt.Add(time.Microsecond)
	if a.Equal(b) || a.Execution.Equal(b.Execution) {
		t.Fatal("different execution timestamp accepted")
	}
	b = a
	b.Execution.AttemptedAt = b.Execution.AttemptedAt.In(time.FixedZone("fixture", 3600))
	if !a.Equal(b) {
		t.Fatal("same instant changed identity")
	}
	for _, tc := range []struct{ local, content, want int64 }{{
		local:   0,
		content: 0,
		want:    1,
	}, {
		local:   3,
		content: 1,
		want:    4,
	}, {
		local:   1,
		content: 8,
		want:    9,
	}} {
		got, err := NextAttemptNumber(tc.local, tc.content)
		if err != nil || got != tc.want {
			t.Fatalf("number=%d error=%v", got, err)
		}
	}
	if _, err := NextAttemptNumber(1, math.MaxInt64); !errors.Is(err, ErrInvalidAttempt) {
		t.Fatal("overflow accepted", err)
	}
}
