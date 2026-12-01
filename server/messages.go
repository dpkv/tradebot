// Copyright (c) 2026 Deepak Vankadaru

package server

import (
	"context"
	"regexp"

	"github.com/bvk/tradebot/namer"
)

// uuidRE matches a lowercase UUID, the form job UIDs take, including as the
// first segment of a child's UID ("<job>/epoch-000001/pos-001").
var uuidRE = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

// nameJobs replaces each job UID in msg with the job's name, so alerts read
// "soxl-wheel-2" rather than a UUID. Jobs only know their UIDs; names are
// the server's and can change, so they are looked up when the message is
// sent. A UUID with no name (an unnamed job, or not a job at all) is left
// as it is.
func (s *Server) nameJobs(ctx context.Context, msg string) string {
	if s.db == nil {
		return msg
	}
	return uuidRE.ReplaceAllStringFunc(msg, func(uid string) string {
		name, id, _, err := namer.ResolveDB(ctx, s.db, uid)
		if err != nil || id != uid || name == "" {
			return uid
		}
		return name
	})
}
