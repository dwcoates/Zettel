package db

import (
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/klauspost/compress/zstd"
	"google.golang.org/protobuf/proto"

	storev1 "zettel/proto/store/v1"
)

// storedframe.go — the two forms an `entry.frame` is stored in, the one function
// that reads either, and the one that writes them.
//
//   - PLAIN: the serialized store.v1.StoreEntry itself.
//   - COMPRESSED: a zero byte, the plain form's length as an unsigned varint,
//     then the plain form compressed with zstd.
//
// A STORED FRAME SAYS WHICH FORM IT IS. A serialized message begins with a
// field's tag, and field number 0 does not exist, so no message begins with a
// byte below 8. The zero byte therefore never begins a plain frame. The bytes 1
// to 7 begin neither form, and proto.Unmarshal refuses them.
//
// A FRAME IS COMPRESSED AS ITS ROW IS WRITTEN, when it is long enough and comes
// out shorter (storedForm). A row from before that is compressed by the next
// rewrite of the file (frameForm, rewriterules.go), so a database holds both
// forms for as long as the store runs, and nothing may tell them apart but
// plainFrame.
//
// WHY ZSTD: the numbers are in docs/optimization/STORE.md, "Design: large
// frames are stored compressed".

// compressedFrameLead is the first byte of a compressed frame.
const compressedFrameLead = 0x00

// maxPlainFrameBytes is the longest plain frame a compressed one may state. It
// is SQLite's own limit on a value, which every plain frame has always met, so
// only a damaged length is above it.
const maxPlainFrameBytes = 1_000_000_000

// The encoder's EncodeAll may leave its content's size out of a frame shorter
// than unstatedSizeBelow, and states it in every longer one. ITS STREAMING FORM
// NEVER STATES IT, so whatever writes compressed frames must use EncodeAll, or
// this reader refuses them.
const unstatedSizeBelow = 256

var (
	errFrameLengthDamaged   = errors.New("the compressed frame's stated length cannot be read")
	errFrameLengthDisagrees = errors.New("the compressed frame does not decompress to its stated length")
)

// compressFramesFrom is the shortest plain frame that is compressed. Below it a
// row is small beside what its page and its indexes cost, and most lines of a
// page are below it, so they are read as before (STORE.md has the timings).
const compressFramesFrom = 1 << 10

// frameEncoders is how many frames are compressed at once: the write path's, and
// a rewrite's beside it. A further one waits for microseconds. Each keeps about
// a megabyte of tables for as long as the store runs.
const frameEncoders = 2

// frameEncoder compresses whole frames, for any number of writers at once.
var frameEncoder = newFrameEncoder()

func newFrameEncoder() *zstd.Encoder {
	encoder, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(frameEncoders), zstd.WithLowerEncoderMem(true))
	if err != nil {
		panic(fmt.Sprintf("shim-store db: the frame encoder's fixed options were refused: %v", err))
	}
	return encoder
}

// storedFrame is the ONE way an entry becomes a stored frame
// (TestEveryStoredFrameIsWrittenThroughOneFunction).
func storedFrame(entry *storev1.StoreEntry) ([]byte, error) {
	plain, err := proto.Marshal(entry)
	if err != nil {
		return nil, err
	}
	return storedForm(plain), nil
}

// storedForm is the form a frame is stored in: compressed when it is long enough
// and that makes it shorter, and as it is otherwise. A frame that is compressed
// already is answered as it is.
func storedForm(frame []byte) []byte {
	if len(frame) < compressFramesFrom || frame[0] == compressedFrameLead {
		return frame
	}
	compressed := binary.AppendUvarint([]byte{compressedFrameLead}, uint64(len(frame)))
	// EncodeAll, never the streaming form: see unstatedSizeBelow.
	compressed = frameEncoder.EncodeAll(frame, compressed)
	if len(compressed) >= len(frame) {
		return frame
	}
	return compressed
}

// frameDecoder decompresses whole frames, for any number of readers at once.
var frameDecoder = newFrameDecoder()

func newFrameDecoder() *zstd.Decoder {
	decoder, err := zstd.NewReader(nil, zstd.WithDecoderMaxMemory(maxPlainFrameBytes), zstd.WithDecodeAllCapLimit(true))
	if err != nil {
		panic(fmt.Sprintf("shim-store db: the frame decoder's fixed options were refused: %v", err))
	}
	return decoder
}

// readStoredFrame is the ONE way a stored frame becomes an entry again, whatever
// form it is in (TestEveryStoredFrameIsReadThroughOneFunction). A frame it
// cannot read is damaged; the caller names the row and records it.
func readStoredFrame(stored []byte) (*storev1.StoreEntry, error) {
	plain, err := plainFrame(stored)
	if err != nil {
		return nil, err
	}
	entry := &storev1.StoreEntry{}
	if err := proto.Unmarshal(plain, entry); err != nil {
		return nil, err
	}
	return entry, nil
}

// plainFrame answers a stored frame's plain form.
func plainFrame(stored []byte) ([]byte, error) {
	if len(stored) == 0 || stored[0] != compressedFrameLead {
		return stored, nil
	}
	length, n := binary.Uvarint(stored[1:])
	// No frame is empty, so a stated length of zero is damage too.
	if n <= 0 || length == 0 || length > maxPlainFrameBytes {
		return nil, errFrameLengthDamaged
	}
	compressed := stored[1+n:]
	// THE STATED LENGTH IS WHAT IS ALLOCATED, and the decoder stops at the block,
	// of 128 KB at most, that would pass it (WithDecodeAllCapLimit). So a damaged
	// length must not reach the allocation: the compressed bytes' own claim has to
	// agree with it first.
	var header zstd.Header
	if err := header.Decode(compressed); err != nil {
		return nil, fmt.Errorf("reading the compressed frame's header: %w", err)
	}
	if header.HasFCS && header.FrameContentSize != length {
		return nil, fmt.Errorf("%w: stated %d bytes, and its compressed bytes claim %d", errFrameLengthDisagrees, length, header.FrameContentSize)
	}
	if !header.HasFCS && length >= unstatedSizeBelow {
		return nil, fmt.Errorf("%w: stated %d bytes, and its compressed bytes claim no size", errFrameLengthDisagrees, length)
	}
	plain, err := frameDecoder.DecodeAll(compressed, make([]byte, 0, length))
	if errors.Is(err, zstd.ErrDecoderSizeExceeded) {
		return nil, fmt.Errorf("%w: stated %d bytes, and it holds more: %w", errFrameLengthDisagrees, length, err)
	}
	if err != nil {
		return nil, fmt.Errorf("decompressing the frame: %w", err)
	}
	if uint64(len(plain)) != length {
		return nil, fmt.Errorf("%w: stated %d bytes, got %d", errFrameLengthDisagrees, length, len(plain))
	}
	return plain, nil
}
