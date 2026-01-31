package queue

type Token string

type Queue interface {
	Enqueue() (Token, error)
	WaitTurn(token Token) error
	Leave(token Token)
}
