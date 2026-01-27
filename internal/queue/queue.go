package queue

type Gate interface {
	TryEnter() bool
	Leave()
}
