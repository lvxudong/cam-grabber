package media

type Kind uint8

const (
	Video Kind = iota + 1
	Audio
)

type Frame struct {
	Kind    Kind
	Codec   byte
	Key     bool
	FrameNo uint32
	DevTS   uint32
	Data    []byte
}
