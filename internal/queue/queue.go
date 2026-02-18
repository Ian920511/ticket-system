package queue

import "context"

type Token string

type Queue interface {
	Enqueue(ctx context.Context) (Token, error)
	WaitTurn(ctx context.Context, token Token) error
	Leave(token Token)
	Close()
}
