package queue

// Gate 表示一个简单的“闸门”接口，用于控制是否允许进入。
type Gate interface {
	TryEnter() bool
	Leave()
}