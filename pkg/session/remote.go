package session

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	. "github.com/xbapps/xbvr/pkg/otel"
	"io"
	"log/slog"
	"net"
	"time"

	"github.com/xbapps/xbvr/pkg/config"
)

type DeoPacket struct {
	Path          string  `json:"path,omitempty"`
	Duration      float64 `json:"duration,omitempty"`
	CurrentTime   float64 `json:"currentTime,omitempty"`
	PlaybackSpeed float64 `json:"playbackSpeed,omitempty"`
	PlayerState   int     `json:"playerState,omitempty"`
}

const PLAYING = 0
const PAUSED = 1
const FINISHED = 2

// maxDeoPacketSize bounds incoming DeoVR remote packets; the advertised body
// length is peer-controlled and was previously used directly in make([]byte),
// so a hostile or buggy peer could force a huge allocation.
const maxDeoPacketSize = 1 << 20 // 1 MiB

var DeoPlayerHost = ""
var DeoRequestHost = ""

// deoDialWarnedAt throttles "cannot reach the DeoVR remote" warnings to one
// per minute; the dial itself retries every second. deoLoop runs on a single
// goroutine (DeoRemote), so no synchronization is needed.
var deoDialWarnedAt time.Time

// DeoRemote reconnects to the DeoVR player forever; it is an infinite loop,
// so it carries no span of its own.
func DeoRemote(ctx context.Context) {
	for {
		deoLoop(ctx)

		time.Sleep(1 * time.Second)
	}
}

// deoLoop drives one DeoVR remote-control connection, returning the first
// error that aborts it (the caller's reconnect loop handles retry). It is
// intentionally not traced: it runs on a tight reconnect cadence and, with the
// remote disabled or unconfigured, would otherwise emit an empty span every
// second. The per-packet work units (TrackSessionFromRemote, encodePacket,
// decodePacket) keep their own spans.
func deoLoop(ctx context.Context) error {
	if DeoPlayerHost == "" || !config.Config.Interfaces.DeoVR.RemoteEnabled {
		return nil
	}
	conn, err := net.Dial("tcp", DeoPlayerHost+":23554")
	if err != nil {
		if time.Since(deoDialWarnedAt) > time.Minute {
			deoDialWarnedAt = time.Now()
			slog.WarnContext(ctx, "Cannot connect to DeoVR remote, will keep retrying", "host", DeoPlayerHost, "error", err)
		}
		return err
	}

	slog.InfoContext(ctx, "Connected to DeoVR")

	for {
		// Read
		err := conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		if err != nil {
			return err
		}

		// Check incoming packet length
		lenBuf := make([]byte, 4)
		_, err = io.ReadFull(conn, lenBuf) // recv data
		if err != nil {
			return err
		}
		bodyLength := binary.LittleEndian.Uint32(lenBuf)

		// Read packet
		if bodyLength > 0 {
			if bodyLength > maxDeoPacketSize {
				return fmt.Errorf("DeoVR remote packet of %d bytes exceeds %d byte limit", bodyLength, maxDeoPacketSize)
			}
			recvBuf := make([]byte, bodyLength)
			_, err = io.ReadFull(conn, recvBuf) // recv data
			if err != nil {
				return err
			}

			packet := decodePacket(ctx, recvBuf)
			go TrackSessionFromRemote(ctx, packet)
		}

		// Write
		err = conn.SetWriteDeadline(time.Now().Add(1 * time.Second))
		if err != nil {
			return err
		}

		// Check if there's command queued, otherwise send ping packet
		packet := encodePacket(ctx, DeoPacket{})
		_, err = conn.Write(packet)
		if err != nil {
			return err
		}
	}
}

func encodePacket(ctx context.Context, packet DeoPacket) []byte {
	ctx, span := XBVRTrace.Start(ctx, "session.encodePacket")
	defer span.End()
	data, _ := json.Marshal(packet)
	header := make([]byte, 4)
	binary.LittleEndian.PutUint32(header, uint32(len(data)))

	return append(header, data...)
}

func decodePacket(ctx context.Context, data []byte) DeoPacket {
	ctx, span := XBVRTrace.Start(ctx, "session.decodePacket")
	defer span.End()
	var packet DeoPacket
	json.Unmarshal(data, &packet)
	return packet
}
