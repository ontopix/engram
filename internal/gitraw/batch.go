package gitraw

import (
	"bufio"
	"context"
	"errors"
	"io"
	"strconv"
	"strings"
)

// A batchReader is private to one synchronous traversal. There is only one
// outstanding request, so a failed exchange cannot misalign later requests.
type batchReader struct {
	format ObjectFormat
	input  io.Writer
	output *bufio.Reader
}

// withBatch owns the pipes and process for the entire traversal, including
// the final EOF and exit status. No reader or Git state survives the call.
func (r *Repository) withBatch(ctx context.Context, use func(Reader) error) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	if r == nil {
		return &Error{Kind: FailureRepository, Op: "start-cat-file", Detail: "repository is unavailable"}
	}
	command := r.runner.command(ctx, "cat-file", "--batch")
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
	reader := &batchReader{format: r.Format, input: input, output: bufio.NewReader(output)}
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

func (r *batchReader) ReadObject(ctx context.Context, oid OID) (Object, error) {
	if err := ctx.Err(); err != nil {
		return Object{}, err
	}
	if oid.Format() != r.format || !oid.Valid() {
		return Object{}, &Error{Kind: FailureMalformed, Op: "read-object", OID: oid, Detail: "object ID does not match repository format"}
	}
	if _, err := io.WriteString(r.input, oid.String()+"\n"); err != nil {
		return Object{}, &Error{Kind: FailureIO, Op: "request-object", OID: oid, Err: err}
	}
	return readBatchResponse(r.output, oid)
}

// A malformed *response* means Git failed to supply evidence. It must not
// become E601, which requires an actual malformed object or wrong type.
// Only an exact "missing" response permits continuing after a read failure.
func readBatchResponse(output *bufio.Reader, oid OID) (Object, error) {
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
