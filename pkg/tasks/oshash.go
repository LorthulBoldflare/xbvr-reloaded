package tasks

import . "github.com/xbapps/xbvr/pkg/otel"

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"go.opentelemetry.io/otel/codes"
	"os"
)

const (
	// ChunkSize = 64k
	ChunkSize = 65536
)

// HashFile generates an OSDB hash for an *os.File.
func HashFile(ctx context.Context, file *os.File) (hash uint64, err error) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.HashFile")
	defer span.End()
	defer func() {
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, "error")
		}
	}()
	fi, err := file.Stat()
	if err != nil {
		return
	}
	if fi.Size() < ChunkSize {
		return 0, fmt.Errorf("file is too small")
	}

	// Read head and tail blocks.
	buf := make([]byte, ChunkSize*2)
	err = readChunk(ctx, file, 0, buf[:ChunkSize])
	if err != nil {
		return
	}
	err = readChunk(ctx, file, fi.Size()-ChunkSize, buf[ChunkSize:])
	if err != nil {
		return
	}

	// Convert to uint64, and sum.
	var nums [(ChunkSize * 2) / 8]uint64
	reader := bytes.NewReader(buf)
	err = binary.Read(reader, binary.LittleEndian, &nums)
	if err != nil {
		return 0, err
	}
	for _, num := range nums {
		hash += num
	}

	return hash + uint64(fi.Size()), nil
}

// Hash generates an OSDB hash for a file.
func Hash(ctx context.Context, path string) (ret1 uint64, retErr error) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.Hash")
	defer span.End()
	defer func() {
		if retErr != nil {
			span.RecordError(retErr)
			span.SetStatus(codes.Error, "error")
		}
	}()
	file, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer file.Close()
	return HashFile(ctx, file)
}

// Read a chunk of a file at `offset` so as to fill `buf`.
func readChunk(ctx context.Context, file *os.File, offset int64, buf []byte) (err error) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.readChunk")
	defer span.End()
	defer func() {
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, "error")
		}
	}()
	n, err := file.ReadAt(buf, offset)
	if err != nil {
		return
	}
	if n != ChunkSize {
		return fmt.Errorf("invalid read %v", n)
	}
	return
}
