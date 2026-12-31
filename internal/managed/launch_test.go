package managed

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"testing/iotest"
)

func TestStartupFraming(t *testing.T) {
	msg := startup{ID: "test"}
	base, err := json.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	for _, size := range []int{511, 512, 513, 4096} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			msg.Tokens.Agent = strings.Repeat("x", size-len(base))
			var pipe bytes.Buffer
			if err := json.NewEncoder(&pipe).Encode(msg); err != nil || pipe.Len() != size+1 {
				t.Fatal("unexpected startup frame")
			}
			input := bufio.NewReader(&pipe)
			var got startup
			if err := readStartup(input, &got); err != nil || got != msg {
				t.Fatal("startup message was not decoded")
			}
			// A launcher sends the ACK only after the child announces readiness.
			pipe.WriteByte(1)
			if err := readStartupACK(input); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestStartupSplitReads(t *testing.T) {
	const frame = "{\"ID\":\"test\"}\n"
	for _, ack := range []string{"\x01", "", "\x00", "\n\x01"} {
		input := bufio.NewReader(iotest.OneByteReader(strings.NewReader(frame + ack)))
		var msg startup
		if err := readStartup(input, &msg); err != nil || msg.ID != "test" {
			t.Fatal("split startup message was not decoded")
		}
		if err := readStartupACK(input); (err == nil) != (ack == "\x01") {
			t.Fatalf("unexpected result for ACK %q", ack)
		}
	}
}

func TestInvalidStartupFrame(t *testing.T) {
	for _, frame := range []string{"", "{}", "{}\x01", "{\n", "{}{}\n"} {
		if readStartup(bufio.NewReader(strings.NewReader(frame)), &startup{}) == nil {
			t.Fatal("accepted invalid startup frame")
		}
	}
}
