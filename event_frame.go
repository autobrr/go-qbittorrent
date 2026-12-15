package qbittorrent

import (
	"bufio"
	"bytes"
	"io"
)

type eventStream struct {
	lines *bufio.Scanner
}

func newEventStream(r io.Reader) *eventStream {
	lines := bufio.NewScanner(r)
	first, afterCR := true, false
	lines.Split(func(data []byte, atEOF bool) (int, []byte, error) {
		line := data
		if first {
			line = bytes.TrimPrefix(line, []byte("\ufeff"))
		} else if afterCR {
			line = bytes.TrimPrefix(line, []byte("\n"))
		}
		if i := bytes.IndexAny(line, "\r\n"); i >= 0 {
			first, afterCR = false, line[i] == '\r'
			return len(data) - len(line) + i + 1, line[:i+1], nil
		}
		if len(line) >= 4096 {
			first, afterCR = false, false
			return len(data), line, nil
		}
		if atEOF && len(line) > 0 {
			return 0, nil, io.ErrUnexpectedEOF
		}
		return 0, nil, nil
	})
	return &eventStream{lines: lines}
}

func (s *eventStream) read(name string, decode func(io.Reader) error) (string, error) {
	for {
		frame := &eventFrame{lines: s.lines}
		if err := frame.nextData(); err != nil {
			return "", err
		}
		if frame.done {
			continue
		}
		var err error
		canMatch := frame.name == "" || frame.name == name
		if canMatch {
			err = decode(frame)
		}
		if !frame.done && frame.name != name {
			if _, skipErr := io.Copy(io.Discard, frame); skipErr != nil {
				return "", skipErr
			}
		}
		if canMatch && frame.name == name {
			return frame.id, err
		}
	}
}

type eventFrame struct {
	lines     *bufio.Scanner
	name, id  string
	data      []byte
	continued bool
	done      bool
}

func (f *eventFrame) Read(p []byte) (int, error) {
	for len(f.data) == 0 {
		if f.done {
			return 0, io.EOF
		}
		if err := f.nextData(); err != nil {
			if err == io.EOF {
				err = io.ErrUnexpectedEOF
			}
			return 0, err
		}
	}
	n := copy(p, f.data)
	f.data = f.data[n:]
	return n, nil
}

func (f *eventFrame) nextData() error {
	var skipping bool
	for f.lines.Scan() {
		line := f.lines.Bytes()
		end := line[len(line)-1]
		more := end != '\n' && end != '\r'
		if skipping {
			skipping = more
			continue
		}
		if f.continued {
			f.data, f.continued = line, more
			return nil
		}
		if data, ok := bytes.CutPrefix(line, []byte("data:")); ok {
			f.data = bytes.TrimPrefix(data, []byte(" "))
			f.continued = more
			return nil
		}
		if more {
			if bytes.HasPrefix(line, []byte("id:")) || bytes.HasPrefix(line, []byte("event:")) {
				return bufio.ErrBufferFull
			}
			skipping = true
			continue
		}
		line = line[:len(line)-1]
		if len(line) == 0 {
			f.done = true
			return nil
		}
		field, value, _ := bytes.Cut(line, []byte(":"))
		value = bytes.TrimPrefix(value, []byte(" "))
		switch string(field) {
		case "event":
			f.name = string(value)
		case "id":
			f.id = string(value)
		case "data":
			f.data = []byte("\n")
			return nil
		}
	}
	if err := f.lines.Err(); err != nil {
		return err
	}
	if f.name != "" || f.id != "" {
		return io.ErrUnexpectedEOF
	}
	return io.EOF
}
