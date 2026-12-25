package mysql

import (
	"context"
	"database/sql"
	"time"

	diag "gmha/internal/domain/sqldiagnostic"
)

const DiagnosticProbe = "feature:sql-diagnostic-v1"

// DiagnosticRequest contains no credentials, executable statements or selectable network destination.
type DiagnosticRequest struct {
	Instance diag.Instance
	Config   diag.Config
	LiveOnly bool
	Since    time.Time
}
type DiagnosticSample struct {
	Sessions     []diag.Session
	ServerUnix   float64
	Capabilities DiagnosticCapabilities
	Events, Slow []diag.StatementEvent
	Digests      []diag.DigestSnapshot
	Warnings     []string
}

func (c DiagnosticClient) Sample(ctx context.Context, db *sql.DB, q DiagnosticRequest) (DiagnosticSample, error) {
	var s DiagnosticSample
	var err error
	s.Sessions, s.ServerUnix, err = c.LiveSessions(ctx, db, q.Instance, q.Config)
	if err != nil {
		return s, err
	}
	s.Capabilities, err = c.Capabilities(ctx, db)
	if err != nil {
		s.Warnings = append(s.Warnings, err.Error())
		return s, nil
	}
	if q.LiveOnly {
		return s, nil
	}
	s.Events, err = c.StatementHistory(ctx, db, q.Instance, s.Capabilities, q.Config)
	if err != nil {
		s.Warnings = append(s.Warnings, "statement history: "+err.Error())
	}
	if s.Capabilities.SlowLogTable {
		s.Slow, err = c.SlowLogEvents(ctx, db, q.Instance, s.Capabilities, q.Since, q.Config)
		if err != nil {
			s.Slow = nil
			s.Warnings = append(s.Warnings, "mysql.slow_log: "+err.Error())
		}
	}
	s.Digests, err = c.DigestSnapshots(ctx, db, q.Instance, s.Capabilities, q.Config)
	if err != nil {
		s.Digests = nil
		s.Warnings = append(s.Warnings, "digest summary: "+err.Error())
	}
	return s, nil
}
