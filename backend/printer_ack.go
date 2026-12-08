package main

// Command acknowledgements.
//
// A printer answers each command on its report topic with the command name,
// the sequence id it was sent with, and either a result or an err_code. The
// site used to publish and report success at once, so a command the printer
// refused - every control command, once firmware 01.10's Authorization
// Control is on - still said "Print started" and wrote the action log.
//
// Now a command waits briefly for its answer. A refusal is an error. No answer
// at all is still treated as sent, since not every firmware echoes every
// command and the publish itself went through.

import (
	"encoding/json"
	"fmt"
	"log"
	"math/rand/v2"
	"strconv"
	"strings"
	"time"
)

// errCodeAuthRejected is what firmware with Authorization Control answers to
// an unsigned LAN command (0x05024007). The printer also raises HMS
// 0500_0500_0001_0007, "MQTT command verification failed".
const errCodeAuthRejected = 84033543

// defaultAckTimeout is how long a command waits for the printer's answer.
const defaultAckTimeout = 4 * time.Second

// errDeveloperMode is the message for errCodeAuthRejected: the fix is on the
// printer, not the site.
const errDeveloperMode = "the printer refused the command (MQTT command verification failed). " +
	"Its firmware only accepts commands from the site with Developer Mode on: " +
	"on the printer screen open Settings > LAN Only Mode and turn on Developer Mode"

// commandReply is one command answer from a report.
type commandReply struct {
	Command    string
	SequenceID string
	Result     string
	Reason     string
	ErrCode    int64
}

// rawReply holds the answer fields as the printer sends them. sequence_id and
// err_code come as strings on some firmware and numbers on others.
type rawReply struct {
	Command    string          `json:"command"`
	SequenceID json.RawMessage `json:"sequence_id"`
	Result     string          `json:"result"`
	Reason     string          `json:"reason"`
	ErrCode    json.RawMessage `json:"err_code"`
}

// looseString reads a JSON string or number as a string.
func looseString(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var n json.Number
	if json.Unmarshal(raw, &n) == nil {
		return n.String()
	}
	return ""
}

// parseCommandReplies pulls command answers out of a report. Answers to print
// commands arrive under "print", ledctrl answers under "system". Periodic
// status pushes (push_status) are not answers.
func parseCommandReplies(payload []byte) []commandReply {
	var msg struct {
		Print  *rawReply `json:"print"`
		System *rawReply `json:"system"`
	}
	if json.Unmarshal(payload, &msg) != nil {
		return nil
	}
	var out []commandReply
	for _, raw := range []*rawReply{msg.Print, msg.System} {
		if raw == nil || raw.Command == "" || raw.Command == "push_status" {
			continue
		}
		seq := looseString(raw.SequenceID)
		if seq == "" {
			continue
		}
		reply := commandReply{Command: raw.Command, SequenceID: seq, Result: raw.Result, Reason: raw.Reason}
		if code := looseString(raw.ErrCode); code != "" {
			reply.ErrCode, _ = strconv.ParseInt(code, 10, 64)
		}
		out = append(out, reply)
	}
	return out
}

// failed says whether the printer refused the command.
func (r commandReply) failed() bool {
	if r.ErrCode != 0 {
		return true
	}
	res := strings.ToLower(r.Result)
	return res == "fail" || res == "failed" || res == "failure" || res == "error"
}

// asError turns a refusal into the message the admin sees.
func (r commandReply) asError() error {
	if r.ErrCode == errCodeAuthRejected {
		return fmt.Errorf("%s", errDeveloperMode)
	}
	detail := r.Reason
	if detail == "" && r.ErrCode != 0 {
		detail = fmt.Sprintf("error code %d (0x%08X)", r.ErrCode, r.ErrCode)
	}
	if detail == "" {
		detail = "no reason given"
	}
	return fmt.Errorf("the printer refused the %s command: %s", r.Command, detail)
}

// pendingCommand is a command waiting for its answer.
type pendingCommand struct {
	command string
	reply   chan commandReply
}

// deliverReplies hands each answer in a report to the command waiting for it.
// It matches on the command name as well as the sequence id, since Bambu
// Studio and Handy number their own commands from small integers too.
func (p *printer) deliverReplies(payload []byte) {
	replies := parseCommandReplies(payload)
	if len(replies) == 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, r := range replies {
		waiting, ok := p.pending[r.SequenceID]
		if !ok || waiting.command != r.Command {
			continue
		}
		delete(p.pending, r.SequenceID)
		select {
		case waiting.reply <- r:
		default:
		}
	}
}

// initialSequence starts this process's command numbering somewhere other
// programs talking to the printer are unlikely to be.
func initialSequence() int {
	return 100000 + rand.IntN(800000)
}

// sendCommand publishes a command and waits for the printer's answer. It
// returns an error when the command could not be sent or the printer refused
// it; a command the printer did not answer in time counts as sent.
func (p *printer) sendCommand(sequence int, command, payload string) error {
	seq := strconv.Itoa(sequence)
	wait := pendingCommand{command: command, reply: make(chan commandReply, 1)}

	p.mu.Lock()
	if p.pending == nil {
		p.pending = map[string]pendingCommand{}
	}
	p.pending[seq] = wait
	timeout := p.ackTimeout
	p.mu.Unlock()

	defer func() {
		p.mu.Lock()
		delete(p.pending, seq)
		p.mu.Unlock()
	}()

	if err := p.publishCommand(payload); err != nil {
		return err
	}

	if timeout == 0 {
		timeout = defaultAckTimeout
	}
	select {
	case reply := <-wait.reply:
		if reply.failed() {
			log.Printf("printer %s: %s refused: result=%q reason=%q err_code=%d",
				p.cfg.Name, command, reply.Result, reply.Reason, reply.ErrCode)
			return reply.asError()
		}
	case <-time.After(timeout):
		log.Printf("printer %s: no answer to %s (sequence %s) within %s; treating it as sent",
			p.cfg.Name, command, seq, timeout)
	}
	return nil
}
