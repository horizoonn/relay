package usecase

import "context"

type Transactor interface {
	WithinTransaction(ctx context.Context, fn func(context.Context) error) error
}

func ValidIdempotencyKey(key string) bool {
	if len(key) < 1 || len(key) > 128 {
		return false
	}
	for i := range len(key) {
		if key[i] < ' ' || key[i] > '~' {
			return false
		}
	}
	return true
}
