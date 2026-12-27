package cli

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/pinepix-ai/pinepix-cli/internal/exitcode"
)

func TestVoiceTTSRoutesByVideo(t *testing.T) {
	job := map[string]any{"id": "1", "status": "SUCCEEDED"}
	run, bodies := newContractApp(t, map[string]any{
		"POST /v1/audio/tts":       job,
		"POST /v1/audio/tts/quote": map[string]any{"credits": 3},
		"POST /v1/videos/dub":      job,
	})
	file := filepath.Join(t.TempDir(), "script.txt")
	if err := os.WriteFile(file, []byte("hello\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name, endpoint string
		args           []string
		want           map[string]any
	}{
		{"speech leaves language unset", "/v1/audio/tts", []string{"voice", "tts", "--text", "hi", "--voice-id", "v"},
			map[string]any{"text": "hi", "voiceId": "v"}},
		{"speech with all options", "/v1/audio/tts",
			[]string{"voice", "tts", "--text-file", file, "--voice-id", "v", "--language", "en", "--model", "m", "--speed", "1.5", "--title", "T"},
			map[string]any{"text": "hello", "voiceId": "v", "language": "en", "modelId": "m", "speed": 1.5, "title": "T"}},
		{"quote", "/v1/audio/tts/quote", []string{"voice", "tts-quote", "--text", "hi"}, map[string]any{"text": "hi"}},
		{"video keeps dubbing", "/v1/videos/dub", []string{"voice", "tts", "--video", "9", "--srt", "1\n00:00:00,000 --> 00:00:01,000\nhi", "--voice-id", "v"},
			map[string]any{"assetId": "9", "language": "zh", "voiceId": "v", "srt": "1\n00:00:00,000 --> 00:00:01,000\nhi"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, data := run(tc.args...)
			if got := bodies["POST "+tc.endpoint]; code != exitcode.OK || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("code=%d data=%v sent=%v want=%v", code, data, got, tc.want)
			}
		})
	}
}

// Invalid input must fail before any request: newContractApp reports every unexpected request.
func TestNewCommandsRejectInvalidInput(t *testing.T) {
	run, _ := newContractApp(t, map[string]any{})
	for _, args := range [][]string{
		{"voice", "tts", "--voice-id", "v"},
		{"voice", "tts", "--text", "hi"},
		{"voice", "tts", "--text", "hi", "--voice-id", "v", "--speed", "3"},
		{"voice", "tts", "--text", "hi", "--voice-id", "v", "--srt", "x"},
		{"voice", "tts", "--text", "hi", "--voice-id", "v", "--video", ""},
		{"voice", "tts", "--text", "hi", "--voice-id", "v", "--video", "9", "--speed", "1.2"},
		{"drama", "quote", "1"},
		{"drama", "quote", "1", "--step", "video"},
		{"drama", "quote", "1", "--jobs", `{"image":{}}`},
		{"drama", "episode", "delete", "1", "--yes"},
		{"video", "run", "--prompt", "p", "--model", "m", "--ref-audio", "1=NOISE"},
	} {
		if code, data := run(args...); code != exitcode.InvalidArgs {
			t.Errorf("%v: code=%d data=%v", args, code, data)
		}
	}
}

func TestDramaQuoteCombinesStepsAndJobs(t *testing.T) {
	run, bodies := newContractApp(t, map[string]any{
		"POST /v1/drama/projects/7/quote": map[string]any{"totalCredits": 12, "sufficient": true},
	})
	code, data := run("drama", "quote", "7", "--step", "bible,script", "--episode", "2", "--jobs", `[{"image":{"prompt":"p"}}]`)
	want := map[string]any{"jobs": []any{
		map[string]any{"planning": map[string]any{"step": "BIBLE"}},
		map[string]any{"planning": map[string]any{"step": "SCRIPT", "episodeNumber": float64(2)}},
		map[string]any{"image": map[string]any{"prompt": "p"}},
	}}
	if got := bodies["POST /v1/drama/projects/7/quote"]; code != exitcode.OK || data["totalCredits"] != float64(12) || !reflect.DeepEqual(got, want) {
		t.Fatalf("code=%d data=%v sent=%v", code, data, got)
	}
}

func TestDramaEpisodeDeleteNeedsConfirmation(t *testing.T) {
	const del = "DELETE /v1/drama/projects/7/episodes/3"
	run, bodies := newContractApp(t, map[string]any{
		"POST /v1/drama/projects/7/episodes": map[string]any{"id": "7"},
		del:                                  map[string]any{"id": "7"},
	})
	if code, data := run("drama", "episode", "add", "7"); code != exitcode.OK {
		t.Fatalf("add: code=%d data=%v", code, data)
	}
	if bodies["POST /v1/drama/projects/7/episodes"] == nil {
		t.Fatal("add must send no body rather than JSON null")
	}
	code, errBody := run("drama", "episode", "delete", "7", "--episode", "3")
	if _, sent := bodies[del]; sent || errBody["code"] != "CONFIRMATION_REQUIRED" {
		t.Fatalf("delete without --yes: code=%d error=%v sent=%v", code, errBody, sent)
	}
	code, data := run("drama", "episode", "delete", "7", "--episode", "3", "--yes")
	if _, sent := bodies[del]; !sent || code != exitcode.OK {
		t.Fatalf("delete with --yes: code=%d data=%v sent=%v", code, data, sent)
	}
}

func TestReferenceAudioRoles(t *testing.T) {
	run, bodies := newContractApp(t, map[string]any{
		"POST /v1/videos/generations":      map[string]any{"id": "1", "status": "SUCCEEDED"},
		"POST /v1/canvas-projects/5/clone": map[string]any{"id": "6"},
	})
	send := func(refs string) map[string]any {
		t.Helper()
		if code, data := run("video", "run", "--prompt", "p", "--model", "m", "--ref-audio", refs); code != exitcode.OK {
			t.Fatalf("code=%d data=%v", code, data)
		}
		return bodies["POST /v1/videos/generations"]
	}
	if got := send("1,2"); !reflect.DeepEqual(got["referenceAudioAssetIds"], []any{"1", "2"}) || got["referenceAudios"] != nil {
		t.Fatalf("plain IDs: %v", got)
	}
	want := []any{map[string]any{"assetId": "1"}, map[string]any{"assetId": "2", "role": "BGM"}}
	if got := send("1,2=bgm"); !reflect.DeepEqual(got["referenceAudios"], want) || got["referenceAudioAssetIds"] != nil {
		t.Fatalf("roles: %v", got)
	}
	if code, _ := run("canvas", "clone", "5", "--name", "copy"); code != exitcode.OK ||
		bodies["POST /v1/canvas-projects/5/clone"]["name"] != "copy" {
		t.Fatalf("clone: code=%d sent=%v", code, bodies)
	}
}
