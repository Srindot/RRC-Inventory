package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestParseCommandReplies(t *testing.T) {
	cases := []struct {
		payload string
		want    []commandReply
	}{
		// What firmware 01.10 answers to an unsigned command
		{`{"print":{"command":"pause","sequence_id":"9901","err_code":84033543}}`,
			[]commandReply{{Command: "pause", SequenceID: "9901", ErrCode: errCodeAuthRejected}}},
		{`{"print":{"command":"project_file","sequence_id":7,"result":"success"}}`,
			[]commandReply{{Command: "project_file", SequenceID: "7", Result: "success"}}},
		{`{"system":{"command":"ledctrl","sequence_id":"12","result":"fail","reason":"busy"}}`,
			[]commandReply{{Command: "ledctrl", SequenceID: "12", Result: "fail", Reason: "busy"}}},
		{`{"print":{"command":"push_status","sequence_id":"4333","gcode_state":"IDLE"}}`, nil},
		{`{"print":{"gcode_state":"IDLE"}}`, nil},
		{`not json`, nil},
	}
	for _, c := range cases {
		got := parseCommandReplies([]byte(c.payload))
		if len(got) != len(c.want) {
			t.Errorf("%s: got %+v", c.payload, got)
			continue
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Errorf("%s: got %+v, want %+v", c.payload, got[i], c.want[i])
			}
		}
	}
}

func TestAuthRejectionNamesDeveloperMode(t *testing.T) {
	err := commandReply{Command: "pause", ErrCode: errCodeAuthRejected}.asError()
	if !strings.Contains(err.Error(), "Developer Mode") {
		t.Errorf("unhelpful message: %v", err)
	}
	if (commandReply{Result: "success"}).failed() {
		t.Error("success read as a failure")
	}
}

// connectedFake starts a printer against the fake broker and waits until it
// is online.
func connectedFake(t *testing.T, answer func([]byte) []byte) *printer {
	t.Helper()
	broker := newFakePrinterMQTT(t, "SERIAL1", "code1234")
	broker.answer = answer
	p := &printer{
		cfg: PrinterConfig{ID: "fake", Name: "fake", Host: "127.0.0.1",
			Serial: "SERIAL1", AccessCode: "code1234"},
		mqttPort:    broker.port(),
		restart:     make(chan struct{}, 1),
		quit:        make(chan struct{}),
		statusRetry: 100 * time.Millisecond,
		ackTimeout:  500 * time.Millisecond,
		sequence:    initialSequence(),
	}
	done := make(chan struct{})
	go func() { p.runStatus(); close(done) }()
	t.Cleanup(func() { close(p.quit); <-done })
	waitFor(t, 10*time.Second, "the connection", func() bool {
		return p.statusConnected() && p.status().Online
	})
	return p
}

// echo answers every command the way the printer does, with err_code set.
func echo(errCode int) func([]byte) []byte {
	return func(payload []byte) []byte {
		var msg map[string]map[string]any
		if json.Unmarshal(payload, &msg) != nil {
			return nil
		}
		for key, body := range msg {
			cmd, _ := body["command"].(string)
			if cmd == "" || cmd == "pushall" {
				return nil
			}
			out, _ := json.Marshal(map[string]any{key: map[string]any{
				"command": cmd, "sequence_id": body["sequence_id"], "err_code": errCode,
			}})
			return out
		}
		return nil
	}
}

// A refused command is an error and is not recorded as an action - the site
// used to say "Print started" here.
func TestRefusedCommandIsAnError(t *testing.T) {
	p := connectedFake(t, echo(errCodeAuthRejected))
	p.mu.Lock()
	p.state = "PAUSE"
	p.mu.Unlock()

	err := p.resume("Nav")
	if err == nil || !strings.Contains(err.Error(), "Developer Mode") {
		t.Fatalf("expected the Developer Mode error, got %v", err)
	}
	if p.status().LastActionBy != nil {
		t.Error("a refused command was recorded as an action")
	}

	if err := p.setLight(true); err == nil {
		t.Error("a refused ledctrl was reported as done")
	}
	if p.status().LightOn {
		t.Error("the light was shown on although the printer refused")
	}
}

func TestAcceptedAndUnansweredCommandsSucceed(t *testing.T) {
	p := connectedFake(t, echo(0))
	p.mu.Lock()
	p.state = "PAUSE"
	p.mu.Unlock()
	if err := p.resume("Nav"); err != nil {
		t.Fatalf("accepted command failed: %v", err)
	}

	quiet := connectedFake(t, nil)
	quiet.mu.Lock()
	quiet.state = "PAUSE"
	quiet.mu.Unlock()
	if err := quiet.resume("Nav"); err != nil {
		t.Fatalf("unanswered command failed: %v", err)
	}
}

// A reply to someone else's command with the same sequence id is ignored.
func TestReplyMustMatchCommand(t *testing.T) {
	p := &printer{}
	wait := pendingCommand{command: "stop", reply: make(chan commandReply, 1)}
	p.pending = map[string]pendingCommand{"5": wait}
	p.deliverReplies([]byte(`{"print":{"command":"pause","sequence_id":"5","err_code":1}}`))
	select {
	case r := <-wait.reply:
		t.Errorf("delivered a reply to another command: %+v", r)
	default:
	}
}

func TestStartRefusesBareGcode(t *testing.T) {
	req := StartRequest{FileName: "part.gcode", BedType: "cool_plate", PlateClear: true}
	if err := validateStart(&req); err == nil || !strings.Contains(err.Error(), ".gcode.3mf") {
		t.Errorf("expected bare .gcode to be refused, got %v", err)
	}
}

func TestSecondStartIsBlockedWhilePending(t *testing.T) {
	fake := newFakePrinterFTP(t)
	p := fakePrinter(fake)
	p.state = "IDLE"
	p.startPendingUntil = time.Now().Add(time.Minute)
	fake.put("a.gcode.3mf", []byte("plate"))

	err := p.startPrint(StartRequest{FileName: "a.gcode.3mf", BedType: "cool_plate", PlateClear: true}, "tester")
	if err == nil || !strings.Contains(err.Error(), "just started") {
		t.Errorf("expected the pending-start guard, got %v", err)
	}

	// Moving off the idle state clears it
	p.applyReport([]byte(`{"print":{"gcode_state":"PREPARE"}}`))
	if !p.startPendingUntil.IsZero() {
		t.Error("pending start not cleared by a state change")
	}
}
