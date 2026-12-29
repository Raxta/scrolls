package managed

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"net"
	"time"
)

const controlTimeout = 3 * time.Second

// Both endpoints prove access to the user's private control key. Bind
// each request and reply to fresh challenges and the exact instance record.
// Neither the key nor a reusable credential travels over the socket.
type challenge struct {
	Server, Client string
	Instance       Instance
}

type statusRequest struct {
	Client        string
	Proof         []byte
	CompareTokens bool
	Stop          bool
}

func proof(key, kind string, q challenge, tokens tokenPair) []byte {
	mac := hmac.New(sha256.New, []byte(key))
	enc := json.NewEncoder(mac)
	_ = enc.Encode(kind)
	_ = enc.Encode(q)
	_ = enc.Encode(tokens)
	return mac.Sum(nil)
}

func (ch *Child) serveControl() {
	for {
		conn, err := ch.listener.Accept()
		if err != nil {
			return
		}
		go ch.reply(conn)
	}
}

func (ch *Child) reply(conn net.Conn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(controlTimeout))
	enc := json.NewEncoder(conn)
	dec := json.NewDecoder(io.LimitReader(conn, 1024))
	q := challenge{Server: rand.Text()}
	if enc.Encode(q.Server) != nil {
		return
	}
	var request statusRequest
	if dec.Decode(&request) != nil {
		return
	}
	ch.mu.Lock()
	q.Instance = ch.instance
	ch.mu.Unlock()
	q.Client = request.Client
	if !hmac.Equal(request.Proof, proof(ch.key, "status", q, tokenPair{})) {
		return
	}
	var tokens tokenPair
	if request.CompareTokens {
		tokens = tokenPair{Schema: 1, Harness: ch.cfg.HarnessToken, Agent: ch.cfg.AgentToken}
	}
	if enc.Encode(proof(ch.key, "reply", q, tokens)) != nil || !request.Stop {
		return
	}
	// Only the launcher that verified this exact reply can authorize a
	// shutdown. The status proof alone never authorizes a state change.
	var stop []byte
	if dec.Decode(&stop) == nil && hmac.Equal(stop, proof(ch.key, "stop", q, tokenPair{})) {
		select {
		case ch.stop <- struct{}{}:
		default:
		}
	}
}

func (c Current) probe(ctx context.Context, tokens *tokenPair) (Instance, error) {
	i, err := c.readInstance()
	if err != nil {
		return Instance{}, err
	}
	return c.control(ctx, i, tokens, false)
}

func (c Current) control(ctx context.Context, i Instance, tokens *tokenPair, stop bool) (Instance, error) {
	key, err := c.controlKey(false)
	if err != nil {
		return Instance{}, err
	}
	deadline := time.Now().Add(controlTimeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	dial := net.Dialer{Deadline: deadline}
	conn, err := dial.DialContext(ctx, "tcp4", i.Control)
	if err != nil {
		return Instance{}, err
	}
	defer conn.Close()
	stopCancel := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stopCancel()
	_ = conn.SetDeadline(deadline)
	dec := json.NewDecoder(io.LimitReader(conn, 1024))
	q := challenge{Client: rand.Text(), Instance: i}
	if err := dec.Decode(&q.Server); err != nil {
		return Instance{}, err
	}
	request := statusRequest{Client: q.Client, Proof: proof(key, "status", q, tokenPair{}), CompareTokens: tokens != nil, Stop: stop}
	enc := json.NewEncoder(conn)
	if err := enc.Encode(request); err != nil {
		return Instance{}, err
	}
	var got []byte
	if err := dec.Decode(&got); err != nil {
		return Instance{}, err
	}
	var pair tokenPair
	if tokens != nil {
		pair = *tokens
	}
	if !hmac.Equal(got, proof(key, "reply", q, pair)) {
		return Instance{}, errors.New("instance or credentials do not match")
	}
	if stop {
		if err := enc.Encode(proof(key, "stop", q, tokenPair{})); err != nil {
			return Instance{}, err
		}
	}
	return i, nil
}
