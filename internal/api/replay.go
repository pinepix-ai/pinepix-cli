package api

import (
	"errors"
	"net/http"
	"strings"

	"github.com/pinepix-ai/pinepix-cli/internal/exitcode"
)

// ignoresIdempotencyKey lists the writes for which the server does not deduplicate by Idempotency-Key.
// The API contract test keeps it in line with the server.
var ignoresIdempotencyKey = []string{
	"POST /v1/assets/{}/promote",
	"DELETE /v1/assets/{}",
	"POST /v1/canvas-projects",
	"PATCH /v1/canvas-projects/{}",
	"POST /v1/canvas-projects/{}/clone",
	"POST /v1/characters",
	"PUT /v1/drama/projects/{}/bible",
	"POST /v1/drama/projects/{}/episodes",
	"DELETE /v1/drama/projects/{}/episodes/{}",
	"POST /v1/drama/projects/{}/episodes/{}/jianying-draft",
	"PUT /v1/drama/projects/{}/episodes/{}/script",
	"PUT /v1/drama/projects/{}/episodes/{}/storyboard",
	"POST /v1/drama/sources/register",
	"POST /v1/jobs/{}/cancel",
	"POST /v1/open/assets/stage",
	"POST /v1/open/assets/stage/confirm",
	"POST /v1/products/{}/confirm-facts",
	"POST /v1/remakes/managed/{}/jianying-draft",
	"POST /v1/remakes/source-people",
	"PATCH /v1/remakes/{}/segments/{}",
	"POST /v1/remakes/{}/segments/{}/select-version",
	"PATCH /v1/remakes/{}/settings",
	"POST /v1/videos/translate/tasks/{}/review/cancel",
	"POST /v1/videos/translate/tasks/{}/review/reopen",
}

// HonorsIdempotencyKey reports whether repeating the request with the same key is safe.
func HonorsIdempotencyKey(method, path string) bool {
	path, _, _ = strings.Cut(path, "?")
	got := strings.Split(method+" "+path, "/")
	for _, pattern := range ignoresIdempotencyKey {
		want := strings.Split(pattern, "/")
		if len(want) != len(got) {
			continue
		}
		match := true
		for i := range want {
			if want[i] != "{}" && want[i] != got[i] {
				match = false
				break
			}
		}
		if match {
			return false
		}
	}
	return true
}

// withRetryGuidance keeps a failed write recoverable: the key may have been generated for this call, so losing it
// would leave the caller no way to retry without risking a second charge.
func withRetryGuidance(err error, method, path, key string, meta *ResponseMeta) error {
	if err == nil || key == "" {
		return err
	}
	honored := HonorsIdempotencyKey(method, path)
	details := map[string]any{}
	if honored {
		details["idempotencyKey"] = key
	}
	if !outcomeUnknown(err, meta) {
		return exitcode.AddDetails(err, details)
	}
	details["outcomeUnknown"] = true
	hint := "; the server may have processed this request, so retry only with --idempotency-key " + key
	if !honored {
		hint = "; the server may have processed this request and does not deduplicate it, so check the current state before retrying"
	}
	err = exitcode.AddDetails(err, details)
	var ce *exitcode.CodedError
	if errors.As(err, &ce) {
		updated := *ce
		updated.Message += hint
		return &updated
	}
	return err
}

func outcomeUnknown(err error, meta *ResponseMeta) bool {
	if meta != nil {
		return meta.StatusCode == http.StatusRequestTimeout || meta.StatusCode >= http.StatusInternalServerError || meta.StatusCode < http.StatusMultipleChoices
	}
	switch exitcode.AsCoded(err).ErrCode {
	case "NETWORK_ERROR", "REQUEST_TIMEOUT", "RESPONSE_READ_ERROR":
		return true
	default:
		return false
	}
}
