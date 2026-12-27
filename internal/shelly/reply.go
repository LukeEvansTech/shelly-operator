package shelly

import (
	"encoding/json"
	"fmt"
	"io"
)

// maxProbeReplyBytes is the longest GET /shelly reply that Probe reads. A
// real one is a flat identity object of well under 1 KiB.
const maxProbeReplyBytes = 64 << 10

// maxRPCReplyBytes is the longest /rpc reply that Client reads. It is
// generous on purpose: Shelly.GetConfig grows with the number of components
// on the device, and a limit below a real reply would make that device
// unmanageable.
const maxRPCReplyBytes = 1 << 20

// decodeReply decodes one JSON value from body into v and drains the rest,
// so that the connection returns to the pool. It reads at most one byte more
// than limit: that byte tells a reply that is too long from one that is cut
// short. After an error the caller's Close drops the connection.
func decodeReply(body io.Reader, limit int64, v any) error {
	lr := &io.LimitedReader{R: body, N: limit + 1}
	err := json.NewDecoder(lr).Decode(v)
	if err == nil {
		_, _ = io.Copy(io.Discard, lr)
	}
	if lr.N <= 0 {
		return fmt.Errorf("reply is longer than %d bytes", limit)
	}
	return err
}

// drain discards what is left of an /rpc reply so that the next request
// reuses the connection. A body over the limit is left unread, and the
// caller's Close then drops the connection.
func drain(body io.Reader) {
	_, _ = io.Copy(io.Discard, io.LimitReader(body, maxRPCReplyBytes+1))
}
