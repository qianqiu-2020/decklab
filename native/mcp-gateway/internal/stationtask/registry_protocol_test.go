package stationtask

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
)

const testRegistryTask = "1234567890abcdef01234567"

func TestRegistryTypedQueriesAndMutations(t *testing.T) {
	requests := []string{
		`{"version":1,"sequence":1,"operation":"query","actor":"web","request_id":"original-request","limit":20,"offset":9007199254740997}`,
		`{"version":1,"sequence":2,"operation":"claim","task_id":"` + testRegistryTask + `","tracks_outcome":true}`,
		`{"version":1,"sequence":3,"operation":"cancel","task_id":"` + testRegistryTask + `","actor":"ai-test"}`,
		`{"version":1,"sequence":4,"operation":"claim","task_id":"` + testRegistryTask + `","request_id":"unsupported"}`,
	}
	var output bytes.Buffer
	queries := 0
	var mutations []QueueRequest
	err := serveRegistry(t.Context(), strings.NewReader(strings.Join(requests, "\n")+"\n"), &output,
		func(ctx context.Context, query ReceiptQuery) ReceiptReply {
			queries++
			if _, exists := ctx.Deadline(); !exists {
				t.Fatal("registry read has no deadline")
			}
			if query.Actor != "web" || query.RequestID == nil || *query.RequestID != "original-request" ||
				query.Limit != 20 || query.Offset != 9007199254740997 {
				t.Fatalf("unexpected typed query: %+v", query)
			}
			return readFailure(404, "task not found")
		}, func(ctx context.Context, request QueueRequest) (bool, error) {
			if _, exists := ctx.Deadline(); !exists {
				t.Fatal("registry mutation has no deadline")
			}
			mutations = append(mutations, request)
			if request.Operation == "cancel" {
				return false, &QueueFailure{403, "cannot cancel another actor task"}
			}
			return false, nil
		})
	expectedClaim := QueueRequest{TaskID: testRegistryTask, Operation: "claim", TracksOutcome: true}
	expectedCancel := QueueRequest{TaskID: testRegistryTask, Operation: "cancel", Requester: "ai-test"}
	if err != nil || queries != 1 || len(mutations) != 2 || mutations[0] != expectedClaim || mutations[1] != expectedCancel {
		t.Fatalf("unexpected reads/writes: error=%v, queries=%d, mutations=%v", err, queries, mutations)
	}
	decoder := json.NewDecoder(&output)
	for index, status := range []int{404, 200, 403, 400} {
		var reply registryReply
		if err := decoder.Decode(&reply); err != nil || reply.Version != 1 || reply.Sequence != uint64(index+1) || reply.Status != status {
			t.Fatalf("unexpected registry reply: %+v, %v", reply, err)
		}
		if status == 200 && (reply.Changed == nil || *reply.Changed) {
			t.Fatal("non-changing mutation must acknowledge changed:false")
		}
	}
	if decoder.Decode(new(registryReply)) != io.EOF {
		t.Fatal("unexpected trailing reply")
	}
}

func TestRegistryRejectsBadFramingBeforeDispatch(t *testing.T) {
	for name, input := range map[string]string{
		"version":           `{"version":0,"sequence":1,"operation":"claim"}` + "\n",
		"zero sequence":     `{"version":1,"sequence":0,"operation":"claim"}` + "\n",
		"duplicate":         `{"version":1,"sequence":1,"operation":"claim","operation":"cancel"}` + "\n",
		"case variant":      `{"version":1,"Sequence":1,"operation":"claim","sequence":2}` + "\n",
		"non-ASCII key":     `{"version":1,"ſequence":1,"operation":"claim","sequence":2}` + "\n",
		"invalid UTF-8":     "{\"version\":1,\"sequence\":1,\"operation\":\"claim\",\"actor\":\"\xff\"}\n",
		"trailing document": `{"version":1,"sequence":1,"operation":"claim"} {}` + "\n",
		"truncated":         `{"version":1,"sequence":1,"operation":"claim"}`,
		"too large":         strings.Repeat(" ", MaxRegistryRequestBytes) + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			var output bytes.Buffer
			err := serveRegistry(t.Context(), strings.NewReader(input), &output,
				func(context.Context, ReceiptQuery) ReceiptReply {
					t.Fatal("invalid frame reached the query handler")
					return ReceiptReply{}
				}, func(context.Context, QueueRequest) (bool, error) {
					t.Fatal("invalid frame reached the mutation handler")
					return false, nil
				})
			if !errors.Is(err, errRegistryFrame) || output.Len() != 0 {
				t.Fatalf("invalid frame did not terminate session silently: %v, %s", err, &output)
			}
		})
	}
}

func TestRegistryOnlyAdmitsLargeImageTaskFrames(t *testing.T) {
	payload := strings.Repeat("x", maxFlashProbeRequestBytes+4096)
	for _, operation := range []string{"image-prepare", "image-download", "query"} {
		t.Run(operation, func(t *testing.T) {
			frame := `{"version":1,"sequence":1,"operation":"` + operation + `","result":{"test":"` + payload + `"}}` + "\n"
			output := new(bytes.Buffer)
			imageCalls := 0
			handlers := &boardRegistryHandlers{
				imagePrepare: func(_ context.Context, req imagePrepareRequest) (imagePrepareReply, error) {
					imageCalls++
					if len(req.Result) <= maxFlashProbeRequestBytes {
						t.Fatal("truncated preparation result")
					}
					return imagePrepareReply{}, nil
				},
				imageDownload: func(_ context.Context, req imageDownloadRequest) (imageDownloadReply, error) {
					imageCalls++
					if len(req.Result) <= maxFlashProbeRequestBytes {
						t.Fatal("truncated cached download receipt")
					}
					return imageDownloadReply{}, nil
				},
			}
			err := serveRegistryWithRuntime(t.Context(), strings.NewReader(frame), output,
				func(context.Context, ReceiptQuery) ReceiptReply {
					t.Fatal("large frame reached the ordinary query handler")
					return ReceiptReply{}
				}, nil, nil, handlers, nil)
			if operation == "query" {
				if !errors.Is(err, errRegistryFrame) || imageCalls != 0 || output.Len() != 0 {
					t.Fatalf("large ordinary query was not rejected: %v", err)
				}
			} else if err != nil || imageCalls != 1 || output.Len() == 0 {
				t.Fatalf("large image receipt was not acknowledged: %v", err)
			}
		})
	}
}

func TestRegistryNeverExecutesStaleSequence(t *testing.T) {
	const claim = `{"version":1,"sequence":1,"operation":"claim","task_id":"` + testRegistryTask + `"}` + "\n"
	var output bytes.Buffer
	mutations := 0
	err := serveRegistry(t.Context(), strings.NewReader(claim+claim), &output, nil,
		func(context.Context, QueueRequest) (bool, error) {
			mutations++
			return true, nil
		})
	if !errors.Is(err, errRegistryFrame) || mutations != 1 || bytes.Count(output.Bytes(), []byte{'\n'}) != 1 {
		t.Fatalf("stale sequence was not fenced: error=%v, calls=%d, replies=%s", err, mutations, &output)
	}
}

func TestRegistryDoesNotAcknowledgeAmbiguousMutation(t *testing.T) {
	const cancel = `{"version":1,"sequence":1,"operation":"cancel","task_id":"` + testRegistryTask + `","actor":"web"}` + "\n"
	var output bytes.Buffer
	mutations := 0
	err := serveRegistry(t.Context(), strings.NewReader(cancel+cancel), &output, nil,
		func(context.Context, QueueRequest) (bool, error) {
			mutations++
			return false, errors.Join(ErrJournalConnection, &QueueFailure{503, "cancel connection lost"})
		})
	if !errors.Is(err, ErrJournalConnection) || mutations != 1 || output.Len() != 0 {
		t.Fatalf("ambiguous update was acknowledged or retried: error=%v, calls=%d, replies=%s", err, mutations, &output)
	}
}

type shortRegistryWriter struct{}

func (shortRegistryWriter) Write(frame []byte) (int, error) { return len(frame) - 1, nil }

func TestRegistryDoesNotProcessAnotherFrameAfterPartialAcknowledgment(t *testing.T) {
	const first = `{"version":1,"sequence":1,"operation":"claim","task_id":"` + testRegistryTask + `"}` + "\n"
	const second = `{"version":1,"sequence":2,"operation":"claim","task_id":"` + testRegistryTask + `"}` + "\n"
	mutations := 0
	err := serveRegistry(t.Context(), strings.NewReader(first+second), shortRegistryWriter{}, nil,
		func(context.Context, QueueRequest) (bool, error) {
			mutations++
			return true, nil
		})
	if !errors.Is(err, io.ErrShortWrite) || mutations != 1 {
		t.Fatalf("did not close after losing a mutation acknowledgment: %v, %d calls", err, mutations)
	}
}
