package discovery

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"unicode/utf8"

	shellyv1alpha1 "github.com/LukeEvansTech/shelly-operator/api/v1alpha1"
	"github.com/LukeEvansTech/shelly-operator/internal/shelly"
)

// defaultProbeConcurrency bounds simultaneous probes when the caller
// doesn't specify a limit.
const defaultProbeConcurrency = 32

// Longest display strings that are kept from a probe reply, in characters.
// Real values stay well below them; a longer one is shortened.
const (
	maxModelLength    = 64
	maxAppLength      = 64
	maxFirmwareLength = 128
	maxNameLength     = 128
)

// maxDeviceIDLength is the longest device id that is accepted. An id names
// one device, so a longer one is refused and not shortened.
const maxDeviceIDLength = 128

// A MAC has 12 hex digits, and at most 5 separators between its 6 bytes.
const (
	macDigits    = 12
	maxMACLength = macDigits + 5
)

// Found is one device that answered a probe during a sweep.
//
// Probing is deliberately unauthenticated: it uses only Shelly.GetDeviceInfo,
// which needs no credentials. Pending-firmware visibility
// (status.availableFirmware) is NOT collected here -- Sys.GetStatus goes
// through POST /rpc and the sweeper holds no password, so on an auth-enabled
// device it could only 401. On firmware 2.0.0 each such 401 mints a nonce
// into a 32-entry circular buffer that the sweeper cannot use; once the
// buffer saturates the device throttles everyone with HTTP 429. The
// reconciler resolves the profile's password and reads it there instead.
type Found struct {
	Host string // host[:port] the device answered at
	Info *shelly.DeviceInfo
}

// probeAll probes every target with bounded concurrency and returns the
// devices that answered. Unreachable and non-Shelly targets are skipped
// silently -- on a subnet sweep most addresses won't answer. So is an answer
// without a usable identity (see acceptable).
// On context cancellation it returns the partial results gathered so far;
// callers must not treat absence from the result as evidence a device is
// gone.
func probeAll(ctx context.Context, hc *http.Client, targets []string, concurrency int) []Found {
	if concurrency < 1 {
		concurrency = defaultProbeConcurrency
	}
	var (
		mu    sync.Mutex
		found []Found
		wg    sync.WaitGroup
		sem   = make(chan struct{}, concurrency)
	)
	for _, target := range targets {
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(target string) {
			defer wg.Done()
			defer func() { <-sem }()
			info, err := shelly.Probe(ctx, hc, target)
			if err != nil || !acceptable(info) {
				return // unreachable, not a Shelly, or unsupported Gen1; skip
			}
			shortenStrings(info)
			f := Found{Host: target, Info: info}
			mu.Lock()
			found = append(found, f)
			mu.Unlock()
		}(target)
	}
	wg.Wait()
	return found
}

// acceptable reports whether a probe reply identifies a supported device: a
// Gen2+ device with a well-formed MAC and an id of a sensible length.
func acceptable(info *shelly.DeviceInfo) bool {
	return info.Gen >= 2 && isMAC(info.MAC) && len(info.ID) <= maxDeviceIDLength
}

// isMAC reports whether mac is 12 hex digits once the separators that
// DeviceObjectName removes are gone.
func isMAC(mac string) bool {
	if len(mac) > maxMACLength {
		return false
	}
	digits := shellyv1alpha1.DeviceObjectName(mac)
	return len(digits) == macDigits && strings.Trim(digits, "0123456789abcdef") == ""
}

// shortenStrings limits the display strings of info, in place. The id and
// the MAC are identifiers and stay as they are.
func shortenStrings(info *shelly.DeviceInfo) {
	info.Model = shorten(info.Model, maxModelLength)
	info.App = shorten(info.App, maxAppLength)
	info.Firmware = shorten(info.Firmware, maxFirmwareLength)
	info.Name = shorten(info.Name, maxNameLength)
}

// shorten returns the first limit characters of s.
func shorten(s string, limit int) string {
	if utf8.RuneCountInString(s) <= limit {
		return s
	}
	return string([]rune(s)[:limit])
}
