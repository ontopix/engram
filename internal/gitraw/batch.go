package gitraw

import (
	"bufio"
	"context"
	"errors"
	"io"
	"math"
	"os/exec"
	"strconv"
	"strings"
)

// A BatchReader is private to one synchronous traversal. There is only one
// outstanding request, so a failed exchange cannot misalign later requests.
type BatchReader struct {
	format ObjectFormat
	input  io.Writer
	output *bufio.Reader
}

// WithBatch lends one sequential, isolated cat-file stream to use. It
// must not escape the callback. Publish the result only if WithBatch
// succeeds, including the final protocol and process checks. Each new
// traversal starts a fresh process, even on an already open Repository.
func (r *Repository) WithBatch(ctx context.Context, use func(Reader) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if r == nil {
		return &Error{Kind: FailureRepository, Op: "start-cat-file", Detail: "repository is unavailable"}
	}
	return WithBatchCommand(ctx, r.runner.command(ctx, "cat-file", "--batch"), r.Format, func(batch *BatchReader) error {
		return use(batch)
	})
}

// WithBatchCommand runs a caller-isolated git cat-file --batch process.
// This permits private bare databases with their own Git configuration.
// The unstarted command must use ctx and have no redirected streams.
func WithBatchCommand(ctx context.Context, command *exec.Cmd, format ObjectFormat, use func(*BatchReader) error) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	if command == nil || command.Stderr != nil || command.Stdin != nil || command.Stdout != nil || use == nil {
		return &Error{Kind: FailureCapability, Op: "start-cat-file"}
	}
	input, err := command.StdinPipe()
	if err != nil {
		return &Error{Kind: FailureIO, Op: "cat-file-stdin", Err: err}
	}
	output, err := command.StdoutPipe()
	if err != nil {
		_ = input.Close()
		return &Error{Kind: FailureIO, Op: "cat-file-stdout", Err: err}
	}
	if err := command.Start(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return &Error{Kind: FailureCapability, Op: "start-cat-file", Err: err}
	}

	// CommandContext kills Git. Also interrupt a blocked read if a child
	// inherited stdout. Stderr goes to the null device, never into a frame.
	stop := context.AfterFunc(ctx, func() { _ = output.Close() })
	defer stop()
	drained := false
	defer func() {
		if !drained {
			// A broken stream may still have a writer blocked on a payload.
			// Abort it before waiting, preserving the first traversal error.
			_ = input.Close()
			_ = command.Process.Kill()
		}
		waitErr := command.Wait()
		if ctx.Err() != nil {
			err = ctx.Err()
		} else if err == nil && waitErr != nil {
			err = &Error{Kind: FailureGit, Op: "wait-cat-file", Err: waitErr}
		}
	}()
	reader := &BatchReader{format: format, input: input, output: bufio.NewReader(output)}
	if err := use(reader); err != nil {
		return err
	}
	if err := input.Close(); err != nil {
		return &Error{Kind: FailureIO, Op: "close-cat-file", Err: err}
	}
	// Nothing is in flight. Any more output is a protocol failure.
	if _, err := reader.output.ReadByte(); err != io.EOF {
		if err == nil {
			err = errors.New("unexpected trailing cat-file output")
		}
		return &Error{Kind: FailureGit, Op: "close-cat-file", Err: err}
	}
	drained = true
	return nil
}

func (r *BatchReader) ReadObject(ctx context.Context, oid OID) (Object, error) {
	return r.ReadObjectLimit(ctx, oid, math.MaxInt64)
}

// ErrObjectLimit stops a traversal before consuming an oversized payload.
var ErrObjectLimit = errors.New("gitraw: object exceeds read budget")

// ReadObjectLimit checks the declared length before reading the body. As
// with other framing errors, a limit failure must end the traversal.
func (r *BatchReader) ReadObjectLimit(ctx context.Context, oid OID, limit int64) (Object, error) {
	if err := ctx.Err(); err != nil {
		return Object{}, err
	}
	if oid.Format() != r.format || !oid.Valid() {
		return Object{}, &Error{Kind: FailureMalformed, Op: "read-object", OID: oid, Detail: "object ID does not match repository format"}
	}
	if _, err := io.WriteString(r.input, oid.String()+"\n"); err != nil {
		return Object{}, &Error{Kind: FailureIO, Op: "request-object", OID: oid, Err: err}
	}
	return readBatchResponse(r.output, oid, limit)
}

// A malformed *response* means Git failed to supply evidence. It must not
// become E601, which requires an actual malformed object or wrong type.
// Only an exact "missing" response permits continuing after a read failure.
func readBatchResponse(output *bufio.Reader, oid OID, limit int64) (Object, error) {
	failure := func(detail string, err error) (Object, error) {
		return Object{}, &Error{Kind: FailureGit, Op: "read-object", OID: oid, Detail: detail, Err: err}
	}
	// ReadSlice bounds an unterminated header by the reader's buffer.
	line, err := output.ReadSlice('\n')
	if err != nil {
		return failure("incomplete cat-file header", err)
	}
	header := string(line[:len(line)-1])
	if header == oid.String()+" missing" {
		return Object{}, &Error{Kind: FailureMissing, Op: "read-object", OID: oid}
	}
	id, fields, _ := strings.Cut(header, " ")
	kind, length, _ := strings.Cut(fields, " ")
	if id != oid.String() {
		return failure("unexpected cat-file object ID", nil)
	}
	switch ObjectType(kind) {
	case TypeBlob, TypeTree, TypeCommit, TypeTag:
	default:
		return failure("invalid cat-file object type", nil)
	}
	size, err := strconv.ParseUint(length, 10, 63)
	if err != nil || (len(length) > 1 && length[0] == '0') {
		return failure("invalid cat-file object size", nil)
	}
	if int64(size) > limit {
		return Object{}, ErrObjectLimit
	}
	// Never allocate the declared size up front. A huge, truncated frame
	// must cost memory proportional only to bytes actually received.
	data, err := io.ReadAll(io.LimitReader(output, int64(size)))
	if err != nil || uint64(len(data)) != size {
		return failure("incomplete cat-file object", err)
	}
	if end, err := output.ReadByte(); err != nil || end != '\n' {
		return failure("invalid cat-file object terminator", err)
	}
	return Object{OID: oid, Type: ObjectType(kind), Data: data}, nil
}
