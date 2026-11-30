package runtime

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
)

type jsonRPCErr struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    string `json:"data,omitempty"`
	Method  string `json:"-"`
}

func (e *jsonRPCErr) Error() string {
	prefix := "json-rpc"
	if e.Method != "" {
		prefix = e.Method
	}
	if e.Data != "" {
		return fmt.Sprintf("%s: %s (%s, code=%d)", prefix, e.Message, e.Data, e.Code)
	}
	return fmt.Sprintf("%s: %s (code=%d)", prefix, e.Message, e.Code)
}

type jsonRPCResult struct {
	result json.RawMessage
	err    error
}

type jsonRPCConn struct {
	stdin  io.WriteCloser
	stdout io.Reader

	nextID  atomic.Int64
	writeMu sync.Mutex

	pendingMu sync.Mutex
	pending   map[int64]chan jsonRPCResult
	closed    bool
	closeErr  error
	done      chan struct{}
	doneOnce  sync.Once

	onNotification func(method string, params json.RawMessage)
	onRequest      func(id json.RawMessage, method string, params json.RawMessage)
}

func newJSONRPCConn(
	stdin io.WriteCloser,
	stdout io.Reader,
	onNotification func(method string, params json.RawMessage),
	onRequest func(id json.RawMessage, method string, params json.RawMessage),
) *jsonRPCConn {
	return &jsonRPCConn{
		stdin:          stdin,
		stdout:         stdout,
		pending:        make(map[int64]chan jsonRPCResult),
		done:           make(chan struct{}),
		onNotification: onNotification,
		onRequest:      onRequest,
	}
}

func (c *jsonRPCConn) Start() {
	go c.readLoop()
}

func (c *jsonRPCConn) Done() <-chan struct{} {
	return c.done
}

func (c *jsonRPCConn) Err() error {
	c.pendingMu.Lock()
	defer c.pendingMu.Unlock()
	return c.closeErr
}

func (c *jsonRPCConn) Close() {
	_ = c.stdin.Close()
}

func (c *jsonRPCConn) readLoop() {
	scanner := bufio.NewScanner(c.stdout)
	scanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)

	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		c.handleLine(line)
	}

	err := scanner.Err()
	if err == nil {
		err = io.EOF
	}
	c.failAllPending(err)
}

func (c *jsonRPCConn) handleLine(line []byte) {
	var raw map[string]json.RawMessage
	if json.Unmarshal(line, &raw) != nil {
		return
	}

	_, hasID := raw["id"]
	_, hasMethod := raw["method"]
	_, hasResult := raw["result"]
	_, hasErr := raw["error"]

	if hasID && (hasResult || hasErr) {
		c.resolveResponse(raw)
		return
	}
	if hasID && hasMethod {
		var method string
		_ = json.Unmarshal(raw["method"], &method)
		if c.onRequest != nil {
			c.onRequest(raw["id"], method, raw["params"])
		} else {
			_ = c.RespondError(raw["id"], -32601, "method not found: "+method)
		}
		return
	}
	if hasMethod && c.onNotification != nil {
		var method string
		_ = json.Unmarshal(raw["method"], &method)
		c.onNotification(method, raw["params"])
	}
}

func (c *jsonRPCConn) resolveResponse(raw map[string]json.RawMessage) {
	var id int64
	if err := json.Unmarshal(raw["id"], &id); err != nil {
		return
	}

	c.pendingMu.Lock()
	ch, ok := c.pending[id]
	if ok {
		delete(c.pending, id)
	}
	c.pendingMu.Unlock()
	if !ok {
		return
	}

	if errRaw, hasErr := raw["error"]; hasErr && string(errRaw) != "null" {
		var rpcErr struct {
			Code    int             `json:"code"`
			Message string          `json:"message"`
			Data    json.RawMessage `json:"data"`
		}
		_ = json.Unmarshal(errRaw, &rpcErr)
		var dataStr string
		if len(rpcErr.Data) > 0 {
			if json.Unmarshal(rpcErr.Data, &dataStr) != nil {
				dataStr = string(rpcErr.Data)
			}
		}
		ch <- jsonRPCResult{
			err: &jsonRPCErr{
				Code:    rpcErr.Code,
				Message: rpcErr.Message,
				Data:    dataStr,
			},
		}
		return
	}
	ch <- jsonRPCResult{result: raw["result"]}
}

func (c *jsonRPCConn) failAllPending(err error) {
	c.pendingMu.Lock()
	if !c.closed {
		c.closed = true
		c.closeErr = err
		for id, ch := range c.pending {
			ch <- jsonRPCResult{err: err}
			delete(c.pending, id)
		}
	}
	c.pendingMu.Unlock()
	c.doneOnce.Do(func() { close(c.done) })
}

func (c *jsonRPCConn) writeJSON(payload any) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_, err = c.stdin.Write(data)
	return err
}

func (c *jsonRPCConn) Request(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := c.nextID.Add(1)
	ch := make(chan jsonRPCResult, 1)

	c.pendingMu.Lock()
	if c.closed {
		err := c.closeErr
		c.pendingMu.Unlock()
		if err == nil {
			err = io.EOF
		}
		return nil, fmt.Errorf("%s: %w", method, err)
	}
	c.pending[id] = ch
	c.pendingMu.Unlock()

	req := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
	}
	if params != nil {
		req["params"] = params
	}
	if err := c.writeJSON(req); err != nil {
		c.pendingMu.Lock()
		delete(c.pending, id)
		c.pendingMu.Unlock()
		return nil, fmt.Errorf("write %s: %w", method, err)
	}

	select {
	case res := <-ch:
		if res.err != nil {
			var rpcErr *jsonRPCErr
			if errors.As(res.err, &rpcErr) {
				rpcErr.Method = method
				return nil, rpcErr
			}
			return nil, fmt.Errorf("%s: %w", method, res.err)
		}
		return res.result, nil
	case <-ctx.Done():
		c.pendingMu.Lock()
		delete(c.pending, id)
		c.pendingMu.Unlock()
		return nil, ctx.Err()
	}
}

func (c *jsonRPCConn) Notify(method string, params any) error {
	msg := map[string]any{
		"jsonrpc": "2.0",
		"method":  method,
	}
	if params != nil {
		msg["params"] = params
	}
	return c.writeJSON(msg)
}

func (c *jsonRPCConn) Respond(id json.RawMessage, result any) error {
	return c.writeJSON(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"result":  result,
	})
}

func (c *jsonRPCConn) RespondError(id json.RawMessage, code int, msg string) error {
	return c.writeJSON(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"error": map[string]any{
			"code":    code,
			"message": msg,
		},
	})
}
