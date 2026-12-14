package output

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/itchyny/gojq"

	"github.com/pinepix-ai/pinepix-cli/internal/exitcode"
)

type Format string

const (
	FormatJSON   Format = "json"
	FormatPretty Format = "pretty"
)

func ParseFormat(raw string) (Format, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "json":
		return FormatJSON, nil
	case "pretty":
		return FormatPretty, nil
	default:
		return "", exitcode.InvalidArg(fmt.Sprintf("unsupported --output format %q (expected json or pretty)", raw))
	}
}

type Writer struct {
	Out    io.Writer
	ErrOut io.Writer
	Format Format
	JQExpr string
}

func (w *Writer) WriteSuccess(data any, meta *Meta) error {
	env := Envelope{
		SchemaVersion: SchemaVersion,
		OK:            true,
		Data:          data,
		Meta:          meta,
	}
	return w.writeValue(env)
}

func (w *Writer) WriteError(err error, meta *Meta) error {
	ce := exitcode.AsCoded(err)
	if meta == nil {
		meta = &Meta{}
	}
	if ce.RequestID != "" && meta.RequestID == "" {
		meta.RequestID = ce.RequestID
	}

	env := Envelope{
		SchemaVersion: SchemaVersion,
		OK:            false,
		Error: &ErrorBody{
			Code:     ce.ErrCode,
			Message:  ce.Message,
			ExitCode: ce.Code,
			Details:  ce.Details,
		},
		Meta: meta,
	}

	// Write structured error envelope to stdout so agents can parse exit-10/11/13/20 details deterministically.
	if writeErr := w.writeJSON(env); writeErr != nil {
		return writeErr
	}
	// Mirror a concise human-readable diagnostic line to stderr.
	if w.ErrOut != nil {
		if meta.RequestID != "" {
			_, _ = fmt.Fprintf(w.ErrOut, "error [%s] (exit %d, requestId=%s): %s\n", ce.ErrCode, ce.Code, meta.RequestID, ce.Message)
		} else {
			_, _ = fmt.Fprintf(w.ErrOut, "error [%s] (exit %d): %s\n", ce.ErrCode, ce.Code, ce.Message)
		}
	}
	return nil
}

// Note writes human-readable progress, auth links, or warnings strictly to stderr.
func (w *Writer) Note(format string, args ...any) {
	if w.ErrOut == nil {
		return
	}
	_, _ = fmt.Fprintf(w.ErrOut, format+"\n", args...)
}

func (w *Writer) writeValue(env Envelope) error {
	if strings.TrimSpace(w.JQExpr) == "" {
		return w.writeJSON(env)
	}

	query, err := gojq.Parse(w.JQExpr)
	if err != nil {
		return exitcode.Wrap(exitcode.InvalidArgs, "INVALID_JQ", fmt.Sprintf("invalid --jq expression: %v", err), err)
	}

	raw, err := json.Marshal(env)
	if err != nil {
		return exitcode.Wrap(exitcode.GeneralError, "ENCODE_ERROR", "failed to encode envelope for --jq", err)
	}
	var generic any
	if err := json.Unmarshal(raw, &generic); err != nil {
		return exitcode.Wrap(exitcode.GeneralError, "DECODE_ERROR", "failed to prepare envelope for --jq", err)
	}

	iter := query.Run(generic)
	for {
		v, ok := iter.Next()
		if !ok {
			break
		}
		if jqErr, isErr := v.(error); isErr {
			return exitcode.Wrap(exitcode.InvalidArgs, "JQ_EVAL_ERROR", fmt.Sprintf("failed evaluating --jq expression: %v", jqErr), jqErr)
		}
		if err := w.writeJSON(v); err != nil {
			return err
		}
	}
	return nil
}

func (w *Writer) writeJSON(v any) error {
	var (
		b   []byte
		err error
	)
	if w.Format == FormatPretty {
		b, err = json.MarshalIndent(v, "", "  ")
	} else {
		b, err = json.Marshal(v)
	}
	if err != nil {
		return exitcode.Wrap(exitcode.GeneralError, "ENCODE_ERROR", "failed to encode JSON output", err)
	}
	_, err = w.Out.Write(append(b, '\n'))
	return err
}
