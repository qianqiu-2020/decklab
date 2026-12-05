package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

type pipeToolRequest struct {
	ID            uint64          `json:"id"`
	Operation     string          `json:"operation"`
	Payload       json.RawMessage `json:"payload,omitempty"`
	Authorization string          `json:"authorization,omitempty"`
	Owner         bool            `json:"owner,omitempty"`
}

type pipeToolReply struct {
	ID     uint64          `json:"id"`
	Result json.RawMessage `json:"result"`
}

type pipeBridge struct {
	writer  io.Writer
	write   sync.Mutex
	mutex   sync.Mutex
	next    uint64
	pending map[uint64]chan json.RawMessage
	done    chan struct{}
}

func newPipeBridge(input io.Reader, output io.Writer) *pipeBridge {
	b := &pipeBridge{writer: output, pending: make(map[uint64]chan json.RawMessage), done: make(chan struct{})}
	go b.readReplies(input)
	return b
}

func (b *pipeBridge) readReplies(input io.Reader) {
	defer close(b.done)
	scanner := bufio.NewScanner(input)
	// A reply may carry the original screenshots, including framing.
	scanner.Buffer(make([]byte, 8192), maxVisualScreenshotResult+1024)
	for scanner.Scan() {
		var reply pipeToolReply
		if json.Unmarshal(scanner.Bytes(), &reply) != nil || reply.ID == 0 || len(reply.Result) == 0 {
			return
		}
		b.mutex.Lock()
		waiter := b.pending[reply.ID]
		delete(b.pending, reply.ID)
		b.mutex.Unlock()
		if waiter != nil {
			waiter <- reply.Result
		}
	}
}

func (b *pipeBridge) post(ctx context.Context, path string, payload []byte, headers http.Header, out any, limit int64) error {
	ctx, cancel := context.WithTimeout(ctx, 3610*time.Second)
	defer cancel()
	unavailable := errors.New("DeckLab control bridge unavailable; check the original operation before retrying")
	reply := make(chan json.RawMessage, 1)
	b.mutex.Lock()
	b.next++
	id := b.next
	b.pending[id] = reply
	b.mutex.Unlock()
	defer func() {
		b.mutex.Lock()
		delete(b.pending, id)
		b.mutex.Unlock()
	}()
	frame, err := json.Marshal(pipeToolRequest{ID: id, Operation: strings.TrimPrefix(path, "/"), Payload: payload,
		Authorization: headers.Get("Authorization"), Owner: headers.Get("X-DeckLab-MCP-Owner") == "1"})
	if err != nil || len(payload) > 65536 || len(frame) >= 96<<10 {
		return errors.New("DeckLab tool request exceeds the private channel limit")
	}
	frame = append(frame, '\n')
	b.write.Lock()
	select {
	case <-b.done:
		b.write.Unlock()
		return unavailable
	case <-ctx.Done():
		b.write.Unlock()
		return unavailable
	default:
	}
	n, err := b.writer.Write(frame)
	b.write.Unlock()
	if err != nil || n != len(frame) {
		return unavailable
	}
	select {
	case result := <-reply:
		if int64(len(result)) > limit || json.Unmarshal(result, out) != nil {
			return errors.New("invalid DeckLab control bridge reply; check the original operation before retrying")
		}
		return nil
	case <-ctx.Done():
		return unavailable
	case <-b.done:
		return unavailable
	}
}
