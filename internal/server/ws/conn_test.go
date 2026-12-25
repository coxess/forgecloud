package ws

import (
	"bufio"
	"net"
	"testing"
)

func TestAcceptKey(t *testing.T) {
	// The example of RFC 6455 section 1.3.
	if got := acceptKey("dGhlIHNhbXBsZSBub25jZQ=="); got != "s3pPLMBiTxaQ9kYGzzhZRbK+xOo=" {
		t.Fatal(got)
	}
}

func TestReadMaskedAndRefuseUnmasked(t *testing.T) {
	for _, c := range []struct {
		frame []byte
		want  string
	}{
		{[]byte{0x81, 0x82, 1, 2, 3, 4, 'h' ^ 1, 'i' ^ 2}, "hi"},
		{[]byte{0x81, 0x02, 'h', 'i'}, ""},
		{[]byte{0x81, 0xFE, 0xFF, 0xFF}, ""},
	} {
		client, server := net.Pipe()
		go func() { _, _ = client.Write(c.frame) }()
		got, err := (&conn{nc: server, r: bufio.NewReader(server)}).read()
		if string(got) != c.want || (err == nil) != (c.want != "") {
			t.Errorf("%v: %q %v", c.frame, got, err)
		}
		_ = client.Close()
		_ = server.Close()
	}
}
