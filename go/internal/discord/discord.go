// Package discord implements Discord's local IPC protocol (overlapped named
// pipes on Windows) with handshake, SET_ACTIVITY, PING/PONG and reconnect.
package discord

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"tadaima/internal/logx"
	"tadaima/internal/win32"
)

const (
	OpHandshake = 0
	OpFrame     = 1
	OpClose     = 2
	OpPing      = 3
	OpPong      = 4
	maxFrame    = 1 << 20
)

var (
	ErrNotConnected = errors.New("discord IPC not connected")
	ErrClosed       = errors.New("discord client closed")
)

type rpcResponse struct {
	Cmd   string          `json:"cmd"`
	Evt   string          `json:"evt"`
	Nonce string          `json:"nonce"`
	Data  json.RawMessage `json:"data"`
}

// Client keeps one connection to the local Discord RPC server, reconnecting
// automatically if Discord restarts.
type Client struct {
	clientID string
	log      *logx.Logger
	onState  func(bool)

	mu         sync.Mutex
	conn       *os.File
	connected  bool
	closed     bool
	stopCh     chan struct{}
	pending    map[string]chan rpcResponse
	readerDone chan struct{}
	last       map[string]any
	hasLast    bool
	lastSent   string // JSON of the last activity written to Discord
	queued     map[string]any
	hasQueued  bool
	flushTimer *time.Timer
	lastSendAt time.Time
}

func New(clientID string, log *logx.Logger, onState func(bool)) *Client {
	log.Enter(clientID)
	defer log.Leave()
	return &Client{
		clientID: clientID,
		log:      log,
		onState:  onState,
		pending:  make(map[string]chan rpcResponse),
		stopCh:   make(chan struct{}),
	}
}

func (c *Client) Connected() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.connected
}

// Start runs the connect/reconnect loop until Close is called.
func (c *Client) Start() {
	c.log.Enter()
	defer c.log.Leave()
	backoff := time.Second
	for {
		c.mu.Lock()
		closed := c.closed
		c.mu.Unlock()
		if closed {
			return
		}

		done, err := c.connect()
		if err != nil {
			c.log.Warn("discord IPC connect pending: %v (retry in %s)", err, backoff)
			c.setState(false)
			c.sleep(backoff)
			backoff *= 2
			if backoff > 10*time.Second {
				backoff = 10 * time.Second
			}
			continue
		}
		c.log.Info("discord IPC connected (client_id=%s)", c.clientID)
		c.setState(true)
		c.replayLast()
		<-done
		c.setState(false)
		c.log.Warn("discord IPC disconnected, reconnecting in 1s")
		c.sleep(time.Second)
	}
}

func (c *Client) sleep(d time.Duration) {
	select {
	case <-time.After(d):
	case <-c.stopCh:
	}
}

func (c *Client) setState(connected bool) {
	if c.onState != nil {
		c.onState(connected)
	}
}

// connect opens the first available Discord IPC pipe and performs HANDSHAKE.
func (c *Client) connect() (chan struct{}, error) {
	c.log.Enter()
	defer c.log.Leave()

	var paths []string
	if custom := os.Getenv("DISCORD_IPC_PATH"); custom != "" {
		paths = append(paths, custom)
	}
	for i := 0; i < 10; i++ {
		paths = append(paths, fmt.Sprintf(`\\?\pipe\discord-ipc-%d`, i))
	}

	var f *os.File
	var lastErr error
	for _, p := range paths {
		h, err := win32.OpenNamedPipe(p)
		if err == nil {
			// os.NewFile detects FILE_FLAG_OVERLAPPED and attaches the handle
			// to Go's netpoller, which Discord's IPC server requires.
			f = os.NewFile(uintptr(h), p)
			c.log.Info("opened overlapped IPC pipe %s", p)
			break
		}
		lastErr = fmt.Errorf("%s: %w", p, err)
		c.log.Trace("pipe unavailable: %v", lastErr)
	}
	if f == nil {
		return nil, lastErr
	}

	// Never call SetDeadline on this overlapped pipe: on Windows Go's
	// netpoller can then miss completion notifications for subsequent reads.
	// Closing the handle from a watchdog unblocks a stuck handshake instead.
	hsDone := make(chan struct{})
	go func() {
		select {
		case <-time.After(5 * time.Second):
			c.log.Warn("discord handshake timed out, closing pipe")
			_ = f.Close()
		case <-hsDone:
		}
	}()
	handshake, _ := json.Marshal(map[string]any{"v": 1, "client_id": c.clientID})
	if err := writeFrame(f, OpHandshake, handshake); err != nil {
		close(hsDone)
		_ = f.Close()
		return nil, fmt.Errorf("handshake write: %w", err)
	}
	c.log.Trace("handshake sent: %s", handshake)

	op, payload, err := readFrame(f)
	close(hsDone)
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("handshake read: %w", err)
	}
	c.log.Trace("handshake reply opcode=%d payload=%s", op, payload)
	if op == OpClose {
		_ = f.Close()
		return nil, errors.New("discord closed the handshake")
	}

	done := make(chan struct{})
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		_ = f.Close()
		return nil, ErrClosed
	}
	c.conn = f
	c.connected = true
	c.readerDone = done
	c.lastSent = "" // Discord has a fresh connection; replay must not be deduped.
	c.mu.Unlock()
	go c.readLoop(f, done)
	return done, nil
}

func (c *Client) readLoop(f *os.File, done chan struct{}) {
	c.log.Enter()
	defer func() {
		c.mu.Lock()
		if c.conn == f {
			c.connected = false
			c.conn = nil
		}
		c.mu.Unlock()
		_ = f.Close()
		close(done)
		c.log.Leave()
	}()

	for {
		op, payload, err := readFrame(f)
		if err != nil {
			c.log.Err("discord IPC read", err)
			return
		}
		c.log.Trace("IPC frame recv opcode=%d len=%d body=%s", op, len(payload), payload)
		switch op {
		case OpFrame:
			var resp rpcResponse
			if err := json.Unmarshal(payload, &resp); err != nil {
				c.log.Warn("malformed IPC frame: %v", err)
				continue
			}
			if resp.Evt == "READY" {
				c.log.Info("discord READY: %s", resp.Data)
			}
			if resp.Evt == "ERROR" {
				c.log.Error("discord RPC error: %s", resp.Data)
			}
			if resp.Nonce != "" {
				c.mu.Lock()
				ch, ok := c.pending[resp.Nonce]
				if ok {
					delete(c.pending, resp.Nonce)
				}
				c.mu.Unlock()
				if ok {
					ch <- resp
				}
			}
		case OpPing:
			c.mu.Lock()
			if c.connected && c.conn == f {
				werr := writeFrame(f, OpPong, payload)
				c.log.Step("IPC PONG sent err=%v", werr)
			}
			c.mu.Unlock()
		case OpPong:
			c.log.Trace("IPC PONG received")
		case OpClose:
			c.log.Info("discord sent CLOSE opcode")
			return
		default:
			c.log.Warn("unexpected IPC opcode=%d", op)
		}
	}
}

// SetActivity queues a SET_ACTIVITY command, coalescing rapid bursts (video
// play/pause/seek events) into the latest state after a short debounce. This
// keeps Discord's IPC rate limit clear so a pause event is never dropped in
// favour of a stale update. A nil activity clears presence immediately.
func (c *Client) SetActivity(activity map[string]any) error {
	c.log.Enter(activity != nil)
	defer c.log.Leave()

	c.mu.Lock()
	c.last = activity
	c.hasLast = true
	if c.closed {
		c.mu.Unlock()
		return ErrClosed
	}
	if !c.connected {
		c.mu.Unlock()
		return ErrNotConnected
	}
	if activity == nil {
		if c.flushTimer != nil {
			c.flushTimer.Stop()
			c.flushTimer = nil
		}
		c.queued = nil
		c.hasQueued = false
		c.mu.Unlock()
		return c.sendActivity(nil)
	}
	c.queued = activity
	c.hasQueued = true
	if c.flushTimer == nil {
		c.flushTimer = time.AfterFunc(150*time.Millisecond, c.flushQueued)
	}
	c.mu.Unlock()
	return nil
}

func (c *Client) flushQueued() {
	c.mu.Lock()
	if !c.hasQueued {
		c.mu.Unlock()
		return
	}
	a := c.queued
	c.queued = nil
	c.hasQueued = false
	c.flushTimer = nil
	c.mu.Unlock()
	if err := c.sendActivity(a); err != nil {
		c.log.Warn("queued SET_ACTIVITY failed: %v", err)
	}
}

// sendActivity writes one SET_ACTIVITY frame. It skips noisy playback
// heartbeats whose only change is normal timestamp drift: the extension
// resends every ~2s while playing, which exceeds Discord's rate limit and
// makes the proxied large image flicker/disappear. Real changes (pause/play,
// seek, episode/title/image/state change, clear) are always sent.
func (c *Client) sendActivity(activity map[string]any) error {
	actJSON, err := json.Marshal(activity)
	if err != nil {
		return err
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return ErrClosed
	}
	if !c.connected {
		c.mu.Unlock()
		return ErrNotConnected
	}
	if reason, skip := c.shouldSkipActivityLocked(activity, string(actJSON)); skip {
		c.mu.Unlock()
		c.log.Trace("SET_ACTIVITY skipped (%s)", reason)
		return nil
	}
	nonce, err := randomNonce()
	if err != nil {
		c.mu.Unlock()
		return err
	}
	ch := make(chan rpcResponse, 1)
	c.pending[nonce] = ch
	cmd := map[string]any{
		"cmd":   "SET_ACTIVITY",
		"args":  map[string]any{"pid": win32.CurrentProcessID(), "activity": activity},
		"nonce": nonce,
	}
	data, err := json.Marshal(cmd)
	if err != nil {
		delete(c.pending, nonce)
		c.mu.Unlock()
		return err
	}
	c.log.Trace("SET_ACTIVITY nonce=%s payload=%s", nonce, data)
	err = writeFrame(c.conn, OpFrame, data)
	if err != nil {
		delete(c.pending, nonce)
		c.mu.Unlock()
		return fmt.Errorf("SET_ACTIVITY write: %w", err)
	}
	c.lastSent = string(actJSON)
	c.lastSendAt = time.Now()
	f := c.conn
	c.mu.Unlock()

	select {
	case resp := <-ch:
		if resp.Evt == "ERROR" {
			return fmt.Errorf("discord SET_ACTIVITY error: %s", resp.Data)
		}
		c.log.Info("SET_ACTIVITY accepted (nonce=%s)", nonce)
		return nil
	case <-time.After(750 * time.Millisecond):
		c.mu.Lock()
		delete(c.pending, nonce)
		still := c.connected && c.conn == f
		c.mu.Unlock()
		if !still {
			return ErrNotConnected
		}
		c.log.Trace("SET_ACTIVITY sent (no reply from Discord within 750ms, assuming ok)")
		return nil
	}
}

func (c *Client) replayLast() {
	c.mu.Lock()
	last, ok := c.last, c.hasLast
	c.mu.Unlock()
	if !ok {
		return
	}
	c.log.Info("replaying presence after reconnect")
	if err := c.sendActivity(last); err != nil {
		c.log.Err("replay SET_ACTIVITY", err)
	}
}

func (c *Client) shouldSkipActivityLocked(next map[string]any, nextJSON string) (string, bool) {
	if c.lastSent == "" || next == nil {
		return "", false
	}
	// Identical payload: resend only occasionally as a keepalive (Discord can
	// silently drop state), but not often enough to cause image flicker.
	if nextJSON == c.lastSent {
		if !c.lastSendAt.IsZero() && time.Since(c.lastSendAt) < 120*time.Second {
			return "identical", true
		}
		return "", false
	}

	var prev map[string]any
	if err := json.Unmarshal([]byte(c.lastSent), &prev); err != nil {
		return "", false
	}
	if !sameActivityExceptTimestamps(prev, next) {
		return "", false
	}

	ps, pe, pok := activityTimestamps(prev)
	ns, ne, nok := activityTimestamps(next)
	// Pause/resume (timestamps removed or added) is a real change.
	if pok != nok {
		return "", false
	}
	if !pok {
		if !c.lastSendAt.IsZero() && time.Since(c.lastSendAt) < 120*time.Second {
			return "unchanged (no timestamps)", true
		}
		return "", false
	}

	// During normal playback anchors stay effectively constant; the extension's
	// 2s heartbeat only jitters by sub-second rounding. Skip that drift so we
	// don't hit Discord's SET_ACTIVITY rate limit (which makes the proxied
	// large image disappear/reappear). Real seeks jump by more than this.
	const drift = int64(3) // seconds
	if abs64(ps-ns) <= drift && abs64(pe-ne) <= drift {
		if !c.lastSendAt.IsZero() && time.Since(c.lastSendAt) < 120*time.Second {
			return "timestamp drift", true
		}
		return "", false // periodic keepalive
	}
	return "", false
}

func sameActivityExceptTimestamps(a, b map[string]any) bool {
	// Compare everything Discord cares about except timestamps (which jitter
	// during normal playback). Map key order is normalized by json.Marshal.
	return jsonString(stripTimestamps(a)) == jsonString(stripTimestamps(b))
}

func stripTimestamps(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		if k == "timestamps" {
			continue
		}
		out[k] = v
	}
	return out
}

func activityTimestamps(a map[string]any) (start, end int64, ok bool) {
	ts, _ := a["timestamps"].(map[string]any)
	if ts == nil {
		return 0, 0, false
	}
	s, hasS := toInt64(ts["start"])
	e, hasE := toInt64(ts["end"])
	if !hasS && !hasE {
		return 0, 0, false
	}
	return s, e, true
}

func activityString(m map[string]any, key string) string {
	v, _ := m[key].(string)
	return v
}

func activityInt(m map[string]any, key string) int64 {
	v, _ := toInt64(m[key])
	return v
}

func activityMap(m map[string]any, key string) map[string]any {
	v, _ := m[key].(map[string]any)
	return v
}

func toInt64(v any) (int64, bool) {
	switch n := v.(type) {
	case int:
		return int64(n), true
	case int64:
		return n, true
	case float64:
		return int64(n), true
	case json.Number:
		i, err := n.Int64()
		return i, err == nil
	default:
		return 0, false
	}
}

func jsonString(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(b)
}

func abs64(n int64) int64 {
	if n < 0 {
		return -n
	}
	return n
}

// Close terminates the connection and stops the reconnect loop.
func (c *Client) Close() {
	c.log.Enter()
	defer c.log.Leave()
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	close(c.stopCh)
	if c.flushTimer != nil {
		c.flushTimer.Stop()
		c.flushTimer = nil
	}
	c.hasQueued = false
	c.queued = nil
	f := c.conn
	c.conn = nil
	c.connected = false
	c.mu.Unlock()
	if f != nil {
		_ = writeFrame(f, OpClose, []byte("{}"))
		_ = f.Close()
	}
}

func randomNonce() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// writeFrame writes header and payload together in a single Write call.
// Discord's named pipe uses message framing, so splitting them can stall.
func writeFrame(w io.Writer, opcode uint32, payload []byte) error {
	frame := make([]byte, 8+len(payload))
	binary.LittleEndian.PutUint32(frame[0:4], opcode)
	binary.LittleEndian.PutUint32(frame[4:8], uint32(len(payload)))
	copy(frame[8:], payload)
	for len(frame) > 0 {
		n, err := w.Write(frame)
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		frame = frame[n:]
	}
	return nil
}

func readFrame(r io.Reader) (uint32, []byte, error) {
	header := make([]byte, 8)
	if _, err := io.ReadFull(r, header); err != nil {
		return 0, nil, err
	}
	op := binary.LittleEndian.Uint32(header[0:4])
	size := binary.LittleEndian.Uint32(header[4:8])
	if size > maxFrame {
		return 0, nil, fmt.Errorf("IPC frame too large: %d", size)
	}
	payload := make([]byte, size)
	if size > 0 {
		if _, err := io.ReadFull(r, payload); err != nil {
			return 0, nil, err
		}
	}
	return op, payload, nil
}
