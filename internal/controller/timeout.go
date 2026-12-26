package controller

import "time"

// reconcileTimeout is the deadline for one whole reconcile of a device. It
// has to be longer than the longest normal run:
//
//   - One HTTP request takes at most 10s (the client timeout). One RPC call
//     takes at most 70s: three attempts (two retries after a 429) of two
//     requests each (a digest challenge), and two waits of 5s.
//   - The largest run writes every section and auth, replaces all 20 schedule
//     jobs a device can hold, and reads everything again: about 65 calls.
//
// A healthy device answers in well under a second. At 2s for each call, plus
// two calls that use all their retries, such a run takes about 4m30s.
//
// A run that reaches the deadline returns an error and is retried with
// back-off. What it already wrote stays on the device, so the next run has
// less to do.
const reconcileTimeout = 5 * time.Minute
