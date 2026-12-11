package domain

import (
	"errors"
	"testing"
)

func TestDeliveryTransitions(t *testing.T) {
	t.Parallel()

	t.Run("acknowledge", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			from    State
			want    State
			wantErr error
		}{
			{
				from: Pending,
				want: Received,
			},
			{
				from: Received,
				want: Received,
			},
			{
				from: Dismissed,
				want: Dismissed,
			},
			{
				from:    Cancelled,
				wantErr: ErrTransition,
			},
		} {
			got, err := (Delivery{State: tc.from}).Acknowledge()
			if !errors.Is(err, tc.wantErr) || got != tc.want {
				t.Fatalf("from=%s: got (%s, %v), want (%s, %v)", tc.from, got, err, tc.want, tc.wantErr)
			}
		}
	})

	t.Run("dismiss", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			from    State
			want    State
			wantErr error
		}{
			{
				from:    Pending,
				wantErr: ErrTransition,
			},
			{
				from: Received,
				want: Dismissed,
			},
			{
				from: Dismissed,
				want: Dismissed,
			},
			{
				from:    Cancelled,
				wantErr: ErrTransition,
			},
		} {
			got, err := (Delivery{State: tc.from}).Dismiss()
			if !errors.Is(err, tc.wantErr) || got != tc.want {
				t.Fatalf("from=%s: got (%s, %v), want (%s, %v)", tc.from, got, err, tc.want, tc.wantErr)
			}
		}
	})
}
