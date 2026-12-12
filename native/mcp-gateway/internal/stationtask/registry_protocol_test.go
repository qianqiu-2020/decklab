package stationtask

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/synctest"
	"time"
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
	if !errors.Is(err, ErrJournalConnection) || RegistryFailureCode(err) != 68 || mutations != 1 || output.Len() != 0 {
		t.Fatalf("ambiguous update was acknowledged or retried: error=%v, calls=%d, replies=%s", err, mutations, &output)
	}
}

func TestRegistryKeepsServingAfterBoardDirectoryTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const input = `{"version":1,"sequence":1,"operation":"board-directory","action":"lookup","serial":"BOARD-A"}` + "\n" +
			`{"version":1,"sequence":2,"operation":"board-directory","action":"lookup","serial":"BOARD-A"}` + "\n"
		var output bytes.Buffer
		calls := 0
		board := &boardRegistryHandlers{directory: func(ctx context.Context, req boardDirectoryRequest) (boardDirectoryReply, error) {
			calls++
			if req.Action != "lookup" || req.Serial == nil || *req.Serial != "BOARD-A" {
				t.Fatalf("unexpected directory read: %+v", req)
			}
			if calls == 1 {
				<-ctx.Done()
				return boardDirectoryReply{}, ctx.Err()
			}
			return boardDirectoryReply{Record: new(boardDirectoryRecord)}, nil
		}}
		err := serveRegistryWithRuntime(t.Context(), strings.NewReader(input), &output, nil, nil, nil, board, nil)
		if err != nil || calls != 2 {
			t.Fatalf("directory timeout interrupted session: calls=%d, error=%v", calls, err)
		}
		decoder := json.NewDecoder(&output)
		var timedOut, next registryReply
		if err := decoder.Decode(&timedOut); err != nil || timedOut.Version != 1 || timedOut.Sequence != 1 ||
			timedOut.Status != 503 || timedOut.Detail != "board catalogue read timed out" || timedOut.Directory != nil {
			t.Fatalf("unexpected directory timeout reply: %+v, %v", timedOut, err)
		}
		if err := decoder.Decode(&next); err != nil || next.Version != 1 || next.Sequence != 2 || next.Status != 200 ||
			next.Directory == nil || next.Directory.Record == nil {
			t.Fatalf("unexpected next directory reply: %+v, %v", next, err)
		}
		if decoder.Decode(new(registryReply)) != io.EOF {
			t.Fatal("unexpected trailing reply")
		}
	})
}

func TestRegistryFlashDeadlineKeepsReadAndWriteOutcomesDistinct(t *testing.T) {
	for _, test := range []struct{ operation, action, detail string }{
		{"board-ssh-login", "", "board-ssh-login timed out"},
		{"terminal-audit", "commands", "terminal-audit timed out"},
		{"terminal-audit", "record", ""},
		{"board-lease", "status", "board-lease timed out"},
		{"board-lease", "check", "board-lease timed out"},
		{"board-lease", "serial-access", "board-lease timed out"},
		{"board-lease", "claim", ""},
		{"board-identity", "touch", "board-identity timed out"},
		{"board-identity", "bind", ""},
		{"board-usage", "list", "board-usage timed out"},
		{"board-usage", "record", "board-usage timed out"},
		{"board-usage", "prune", "board-usage timed out"},
		{"artifact", "read", "artifact timed out"},
		{"artifact", "task", "artifact timed out"},
		{"artifact", "scan", "artifact timed out"},
		{"artifact", "change", ""},
		{"terminal-journal", "login-metadata", "terminal-journal timed out"},
		{"terminal-journal", "capture", "terminal-journal timed out"},
		{"terminal-journal", "history", "terminal-journal timed out"},
		{"terminal-journal", "identified", "terminal-journal timed out"},
		{"terminal-journal", "save-login", ""},
		{"flash-observation", "get", "USB flash target read timed out"},
		{"flash-observation", "presence", "USB flash target read timed out"},
		{"flash-observation", "recoverable", "USB flash target read timed out"},
		{"flash-observation", "snapshot", ""},
		{"image-prepare", "cache", "flash cache reference read timed out"},
		{"image-prepare", "accept", ""},
	} {
		t.Run(test.operation+"/"+test.action, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				first := `{"version":1,"sequence":1,"operation":"` + test.operation + `","action":"` + test.action + `"}`
				if test.action == "" {
					first = `{"version":1,"sequence":1,"operation":"` + test.operation + `"}`
				}
				second := `{"version":1,"sequence":2,"operation":"flash-observation","action":"presence"}`
				var output bytes.Buffer
				calls := 0
				advance := func(ctx context.Context) {
					calls++
					if calls == 1 {
						<-ctx.Done()
					}
				}
				board := &boardRegistryHandlers{
					boardLogin: func(ctx context.Context, _ string) (*boardSSHLogin, error) {
						advance(ctx)
						return nil, ctx.Err()
					},
					terminalAudit: func(ctx context.Context, _ terminalInputAuditRequest) (terminalInputAuditReply, error) {
						advance(ctx)
						return terminalInputAuditReply{}, ctx.Err()
					},
					lease: func(ctx context.Context, _ boardLeaseRequest) (boardLeaseReply, error) {
						advance(ctx)
						return boardLeaseReply{}, ctx.Err()
					},
					identity: func(ctx context.Context, _ boardIdentityRequest) (boardIdentityReply, error) {
						advance(ctx)
						return boardIdentityReply{}, ctx.Err()
					},
					usage: func(ctx context.Context, _ boardUsageRequest) (boardUsageReply, error) {
						advance(ctx)
						return boardUsageReply{}, ctx.Err()
					},
					artifact: func(ctx context.Context, _ artifactJournalRequest) (artifactJournalReply, error) {
						advance(ctx)
						return artifactJournalReply{}, ctx.Err()
					},
					terminal: func(ctx context.Context, _ terminalJournalRequest) (terminalJournalReply, error) {
						advance(ctx)
						return terminalJournalReply{}, ctx.Err()
					},
					observeFlash: func(ctx context.Context, _ flashObservationRequest) (flashObservationReply, error) {
						advance(ctx)
						targets := []flashObservationRow{}
						return flashObservationReply{Targets: &targets}, nil
					},
					imagePrepare: func(ctx context.Context, _ imagePrepareRequest) (imagePrepareReply, error) {
						advance(ctx)
						return imagePrepareReply{Cache: new(imageCacheSnapshot)}, nil
					},
				}
				err := serveRegistryWithRuntime(t.Context(), strings.NewReader(first+"\n"+second+"\n"), &output, nil, nil, nil, board, nil)
				if test.detail == "" {
					if RegistryFailureCode(err) != 67 || calls != 1 || output.Len() != 0 {
						t.Fatalf("uncertain write unexpectedly acknowledged: calls=%d, replies=%s, err=%v", calls, &output, err)
					}
					return
				}
				if err != nil || calls != 2 {
					t.Fatalf("read timeout interrupted session: calls=%d, err=%v", calls, err)
				}
				decoder := json.NewDecoder(&output)
				var timedOut, next registryReply
				if err := decoder.Decode(&timedOut); err != nil || timedOut.Version != 1 || timedOut.Sequence != 1 ||
					timedOut.Status != 503 || timedOut.Detail != test.detail || timedOut.FlashObservation != nil || timedOut.ImagePrepare != nil {
					t.Fatalf("unexpected timed-out read reply: %+v, %v", timedOut, err)
				}
				if err := decoder.Decode(&next); err != nil || next.Sequence != 2 || next.Status != 200 || next.FlashObservation == nil {
					t.Fatalf("unexpected next reply: %+v, %v", next, err)
				}
			})
		})
	}
}

func TestRegistryBoardDirectoryTimeoutDoesNotMaskConnectionLoss(t *testing.T) {
	const read = `{"version":1,"sequence":1,"operation":"board-directory","action":"lookup","serial":"BOARD-A"}` + "\n"
	for name, connection := range map[string]error{"journal": ErrJournalConnection, "sql": sql.ErrConnDone} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var output bytes.Buffer
				calls := 0
				board := &boardRegistryHandlers{directory: func(ctx context.Context, _ boardDirectoryRequest) (boardDirectoryReply, error) {
					calls++
					<-ctx.Done()
					return boardDirectoryReply{}, errors.Join(connection, ctx.Err())
				}}
				err := serveRegistryWithRuntime(t.Context(), strings.NewReader(read), &output, nil, nil, nil, board, nil)
				if !errors.Is(err, connection) || calls != 1 || output.Len() != 0 {
					t.Fatalf("connection loss did not close the session: calls=%d, error=%v, replies=%s", calls, err, &output)
				}
			})
		})
	}
}

func TestRegistryTimeoutStillClosesWhenWriteOrParentStops(t *testing.T) {
	t.Run("write", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			const input = `{"version":1,"sequence":1,"operation":"cancel","task_id":"` + testRegistryTask + `","actor":"web"}` + "\n"
			var output bytes.Buffer
			err := serveRegistry(t.Context(), strings.NewReader(input), &output, nil, func(ctx context.Context, _ QueueRequest) (bool, error) {
				<-ctx.Done()
				return false, ctx.Err()
			})
			if !errors.Is(err, context.DeadlineExceeded) || output.Len() != 0 {
				t.Fatalf("write timeout was acknowledged: error=%v, replies=%s", err, &output)
			}
		})
	})
	t.Run("parent", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			const input = `{"version":1,"sequence":1,"operation":"board-directory","action":"lookup","serial":"BOARD-A"}` + "\n"
			var output bytes.Buffer
			parent, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			board := &boardRegistryHandlers{directory: func(ctx context.Context, _ boardDirectoryRequest) (boardDirectoryReply, error) {
				<-ctx.Done()
				return boardDirectoryReply{}, ctx.Err()
			}}
			err := serveRegistryWithRuntime(parent, strings.NewReader(input), &output, nil, nil, nil, board, nil)
			if !errors.Is(err, context.DeadlineExceeded) || output.Len() != 0 {
				t.Fatalf("parent timeout was acknowledged: error=%v, replies=%s", err, &output)
			}
		})
	})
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
	if !errors.Is(err, io.ErrShortWrite) || RegistryFailureCode(err) != 66 || mutations != 1 {
		t.Fatalf("did not close after losing a mutation acknowledgment: %v, %d calls", err, mutations)
	}
}

func TestRegistryQueryTimeoutAndConnectionLoss(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const input = `{"version":1,"sequence":1,"operation":"query","actor":"web"}` + "\n" +
			`{"version":1,"sequence":2,"operation":"query","actor":"web"}` + "\n"
		var output bytes.Buffer
		calls := 0
		err := serveRegistry(t.Context(), strings.NewReader(input), &output, func(ctx context.Context, _ ReceiptQuery) ReceiptReply {
			calls++
			if calls == 1 {
				<-ctx.Done()
				return receiptUnavailable(ctx.Err(), "task receipts unavailable")
			}
			return readFailure(404, "task not found")
		}, nil)
		if err != nil || calls != 2 || !strings.Contains(output.String(), "task receipt read timed out") ||
			!strings.Contains(output.String(), "task not found") {
			t.Fatalf("query retry: %v, %s", err, &output)
		}
		for _, lost := range []error{ErrJournalConnection, sql.ErrConnDone} {
			err = serveRegistry(t.Context(), strings.NewReader(input), io.Discard, func(ctx context.Context, _ ReceiptQuery) ReceiptReply {
				<-ctx.Done()
				return receiptUnavailable(lost, "task receipts unavailable")
			}, nil)
			if !errors.Is(err, lost) {
				t.Fatalf("connection loss masked by deadline: %v", err)
			}
		}
	})
}
