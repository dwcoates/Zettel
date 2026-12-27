// Package backward reads the lines of a file from its end toward its start, for
// a question whose answer mostly lies close before the end of a long file.
package backward

import "bytes"

// Lines hands visit every line within [start, end) of a file, the last one
// first, until visit answers that it is done. at is where the line begins, and
// the line keeps its newline. The last line may have none.
//
// ONLY WHOLE LINES ARE VISITED. A window that begins inside the file drops its
// leading line, because that line is a fragment rather than a record.
//
// IT READS `piece` BYTES FIRST AND THEN AS MUCH AGAIN AS IT HAS READ, so the
// cost is at most twice the distance to the answer, or one piece. Every byte is
// read once: a line whose beginning is not read yet is kept, and visited once it
// is whole. read fills buf from the file at off.
func Lines(read func(buf []byte, off int64) error, start, end, piece int64, visit func(at int64, line []byte) (done bool, err error)) error {
	if piece <= 0 {
		panic("backward: Lines needs a first piece of at least one byte")
	}
	// head is the line that `from` lies in, from there to its end, or to the
	// window's: where it begins is not known until what precedes it is read.
	var head []byte
	for from := end; from > start; {
		next := max(from-piece, start)
		buf := make([]byte, from-next, from-next+int64(len(head)))
		if err := read(buf, next); err != nil {
			return err
		}
		buf = append(buf, head...)
		from, piece = next, end-next
		nl := bytes.IndexByte(buf, '\n')
		if nl < 0 {
			head = buf
			continue
		}
		if done, err := visitLines(buf[nl+1:], from+int64(nl+1), visit); done || err != nil {
			return err
		}
		head = buf[:nl+1]
	}
	if start > 0 {
		return nil
	}
	// The file's first line has nothing before it, so it is whole.
	_, err := visitLines(head, 0, visit)
	return err
}

// visitLines visits the lines of buf, the last one first. buf begins at a line's
// start, which is at `base` in the file.
func visitLines(buf []byte, base int64, visit func(int64, []byte) (bool, error)) (bool, error) {
	for end := len(buf); end > 0; {
		begin := bytes.LastIndexByte(buf[:end-1], '\n') + 1
		if done, err := visit(base+int64(begin), buf[begin:end]); done || err != nil {
			return done, err
		}
		end = begin
	}
	return false, nil
}
