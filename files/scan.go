package files

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"strings"
	"time"
)

const (
	scanTime  = time.Minute
	chunkSize = 64 << 10
)

// Scanner looks for viruses with a ClamAV server.
type Scanner struct{ Address string } // host:port

// Scan returns the name of the virus it found, or "". An error says nothing
// about the file.
func (s Scanner) Scan(ctx context.Context, data []byte) (virus string, err error) {
	d := net.Dialer{Timeout: 5 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", s.Address)
	if err != nil {
		return "", err
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetDeadline(time.Now().Add(scanTime)); err != nil {
		return "", err
	}
	if _, err := io.WriteString(conn, "zINSTREAM\x00"); err != nil {
		return "", err
	}
	size := make([]byte, 4)
	for len(data) > 0 {
		n := min(len(data), chunkSize)
		binary.BigEndian.PutUint32(size, uint32(n)) // #nosec G115 -- at most chunkSize
		if _, err := conn.Write(append(size[:4:4], data[:n]...)); err != nil {
			return "", err
		}
		data = data[n:]
	}
	if _, err := conn.Write(make([]byte, 4)); err != nil {
		return "", err
	}
	raw, err := io.ReadAll(io.LimitReader(conn, 1024))
	if err != nil {
		return "", err
	}
	answer := strings.TrimPrefix(strings.TrimSpace(strings.TrimRight(string(raw), "\x00")), "stream: ")
	if answer == "OK" {
		return "", nil
	}
	if name, ok := strings.CutSuffix(answer, " FOUND"); ok {
		return name, nil
	}
	return "", fmt.Errorf("the virus scanner answered %q", answer)
}
