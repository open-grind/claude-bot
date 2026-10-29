package reach

import "io"

type Error struct {
	Service string
	Err     error
}

func (e *Error) Error() string {
	return e.Err.Error()
}

func (e *Error) Unwrap() error {
	return e.Err
}

type Body struct {
	io.ReadCloser
	Mark func(error) error
}

func (b *Body) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil {
		err = b.Mark(err)
	}
	return n, err
}
