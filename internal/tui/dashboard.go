package tui

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/aBITnav/csql/internal/dbinspect"
	"github.com/aBITnav/csql/internal/explain"
	"github.com/aBITnav/csql/internal/instance"
)

// Tab identifies the active panel in `csql top --tui`.
type Tab int

const (
	TabActive Tab = iota
	TabLocks
	TabSlow
)

// Actions defines optional live callbacks for refreshing, running EXPLAIN, and cancelling a backend PID.
type Actions struct {
	Refresh func(ctx context.Context) (dbinspect.TopSnapshot, error)
	Explain func(ctx context.Context, sqlText string) (explain.Report, error)
	Cancel  func(ctx context.Context, pid string) error
}

// Model holds pure testable state for the interactive full-screen Cloud SQL DBA dashboard.
type Model struct {
	Instance      string
	Engine        instance.Engine
	Tab           Tab
	Selected      int
	Snap          dbinspect.TopSnapshot
	StatusMessage string
	ExplainReport *explain.Report
	PendingCancel string // non-empty when waiting for explicit y/N confirmation to cancel a PID
	Quit          bool
}

// NewModel initializes a Dashboard Model with an initial snapshot.
func NewModel(inst string, snap dbinspect.TopSnapshot) *Model {
	return &Model{
		Instance: inst,
		Engine:   snap.Health.Engine,
		Tab:      TabActive,
		Snap:     snap,
	}
}

// HandleKey processes a single keyboard command (q, 1/2/3, j/k, r, e, c, y/n) deterministically.
func (m *Model) HandleKey(ctx context.Context, key byte, act Actions) {
	// Confirmation gate for query cancellation (pg_cancel_backend / KILL QUERY)
	if m.PendingCancel != "" {
		switch key {
		case 'y', 'Y':
			pid := m.PendingCancel
			m.PendingCancel = ""
			if act.Cancel == nil {
				m.StatusMessage = "Cancel backend callback not configured"
				return
			}
			if err := act.Cancel(ctx, pid); err != nil {
				m.StatusMessage = fmt.Sprintf("Cancel PID %s failed: %v", pid, err)
			} else {
				m.StatusMessage = fmt.Sprintf("Sent cancel signal to PID %s", pid)
			}
		default:
			m.StatusMessage = fmt.Sprintf("Cancelled abort for PID %s", m.PendingCancel)
			m.PendingCancel = ""
		}
		return
	}

	switch key {
	case 'q', 'Q', 3: // q or Ctrl+C
		m.Quit = true
	case '1':
		m.Tab = TabActive
		m.Selected = 0
		m.ExplainReport = nil
	case '2':
		m.Tab = TabLocks
		m.Selected = 0
		m.ExplainReport = nil
	case '3':
		m.Tab = TabSlow
		m.Selected = 0
		m.ExplainReport = nil
	case 'j':
		if max := m.rowCount(); max > 0 && m.Selected < max-1 {
			m.Selected++
		}
	case 'k':
		if m.Selected > 0 {
			m.Selected--
		}
	case 'r', 'R':
		if act.Refresh != nil {
			if snap, err := act.Refresh(ctx); err != nil {
				m.StatusMessage = "Refresh error: " + err.Error()
			} else {
				m.Snap = snap
				m.StatusMessage = "Refreshed at " + time.Now().Format("15:04:05")
			}
		}
	case 'e', 'E':
		q := m.selectedQuery()
		if q == "" {
			m.StatusMessage = "No query selected for EXPLAIN"
			return
		}
		if act.Explain == nil {
			m.StatusMessage = "EXPLAIN is unavailable for this connection"
			return
		}
		rep, err := act.Explain(ctx, q)
		if err != nil {
			m.StatusMessage = "EXPLAIN failed: " + err.Error()
		} else {
			m.ExplainReport = &rep
			m.StatusMessage = fmt.Sprintf("EXPLAIN cost=%.1f issues=%d", rep.TotalCost, len(rep.Issues))
		}
	case 'c', 'C':
		if m.Tab != TabActive || m.Selected >= len(m.Snap.ActiveQueries) {
			m.StatusMessage = "Select an active query in Tab [1] to cancel"
			return
		}
		pid := m.Snap.ActiveQueries[m.Selected].PID
		m.PendingCancel = pid
		m.StatusMessage = fmt.Sprintf("CONFIRM: Cancel query PID %s? Press [y] to confirm or any other key to abort.", pid)
	}
}

func (m *Model) rowCount() int {
	switch m.Tab {
	case TabActive:
		return len(m.Snap.ActiveQueries)
	case TabLocks:
		return len(m.Snap.Locks)
	case TabSlow:
		return len(m.Snap.SlowQueries)
	default:
		return 0
	}
}

func (m *Model) selectedQuery() string {
	switch m.Tab {
	case TabActive:
		if m.Selected < len(m.Snap.ActiveQueries) {
			return m.Snap.ActiveQueries[m.Selected].Query
		}
	case TabLocks:
		if m.Selected < len(m.Snap.Locks) {
			return m.Snap.Locks[m.Selected].BlockedQuery
		}
	case TabSlow:
		if m.Selected < len(m.Snap.SlowQueries) {
			return m.Snap.SlowQueries[m.Selected].Query
		}
	}
	return ""
}

// Render produces the full-screen ANSI dashboard view for the current state.
func (m *Model) Render() string {
	var b strings.Builder
	h := m.Snap.Health

	b.WriteString("\033[H\033[2J")
	fmt.Fprintf(&b, "\033[1;36m csql top --tui \033[0m  %s (%s %s)  |  Conns: %d/%d (%.1f%%)  Cache: %.2f%%  Locks: %d\n",
		m.Instance, h.Engine, h.ServerVersion, h.TotalConnections, h.MaxConnections, h.ConnectionPct, h.CacheHitRatioPct, h.WaitingOnLocks)
	b.WriteString(strings.Repeat("─", 96) + "\n")

	tabs := []string{
		fmt.Sprintf("[1] Active (%d)", len(m.Snap.ActiveQueries)),
		fmt.Sprintf("[2] Locks (%d)", len(m.Snap.Locks)),
		fmt.Sprintf("[3] Slow Digests (%d)", len(m.Snap.SlowQueries)),
	}
	for i, lbl := range tabs {
		if Tab(i) == m.Tab {
			fmt.Fprintf(&b, "\033[1;30;46m %s \033[0m ", lbl)
		} else {
			fmt.Fprintf(&b, " %s  ", lbl)
		}
	}
	b.WriteString("\n\n")

	switch m.Tab {
	case TabActive:
		fmt.Fprintf(&b, "  %-8s %-14s %-12s %-8s %s\n", "PID", "USER", "STATE", "TIME(s)", "QUERY")
		for i, q := range m.Snap.ActiveQueries {
			cur := "  "
			if i == m.Selected {
				cur = "\033[1;36m> \033[0m"
			}
			fmt.Fprintf(&b, "%s%-8s %-14s %-12s %-8.2f %s\n", cur, q.PID, q.User, q.State, q.DurationSec, dbinspect.TruncateQuery(q.Query, 58))
		}
		if len(m.Snap.ActiveQueries) == 0 {
			b.WriteString("  (no active queries)\n")
		}
	case TabLocks:
		fmt.Fprintf(&b, "  %-10s %-10s %-8s %s\n", "BLOCKED", "BLOCKER", "WAIT(s)", "BLOCKED QUERY")
		for i, l := range m.Snap.Locks {
			cur := "  "
			if i == m.Selected {
				cur = "\033[1;33m> \033[0m"
			}
			fmt.Fprintf(&b, "%s%-10s %-10s %-8.1f %s\n", cur, l.BlockedPID, l.BlockingPID, l.WaitSeconds, dbinspect.TruncateQuery(l.BlockedQuery, 60))
		}
		if len(m.Snap.Locks) == 0 {
			b.WriteString("  (zero lock contention)\n")
		}
	case TabSlow:
		fmt.Fprintf(&b, "  %-8s %-10s %-10s %s\n", "CALLS", "MEAN(ms)", "TOTAL(ms)", "QUERY DIGEST")
		for i, s := range m.Snap.SlowQueries {
			cur := "  "
			if i == m.Selected {
				cur = "\033[1;35m> \033[0m"
			}
			fmt.Fprintf(&b, "%s%-8d %-10.2f %-10.1f %s\n", cur, s.Calls, s.MeanTimeMs, s.TotalTimeMs, dbinspect.TruncateQuery(s.Query, 60))
		}
		if len(m.Snap.SlowQueries) == 0 {
			b.WriteString("  (no slow query digests available)\n")
		}
	}

	if m.ExplainReport != nil {
		b.WriteString("\n\033[1;33mEXPLAIN Drill-Down:\033[0m ")
		fmt.Fprintf(&b, "totalCost=%.2f  issues=%d\n", m.ExplainReport.TotalCost, len(m.ExplainReport.Issues))
		for _, iss := range m.ExplainReport.Issues {
			fmt.Fprintf(&b, "  • [%s] %s — %s\n", iss.Code, iss.Message, iss.Recommendation)
		}
		for _, idx := range m.ExplainReport.CandidateIndexes {
			fmt.Fprintf(&b, "  + %s\n", idx)
		}
	}

	b.WriteString("\n" + strings.Repeat("─", 96) + "\n")
	if m.StatusMessage != "" {
		fmt.Fprintf(&b, "\033[1;33mStatus:\033[0m %s\n", m.StatusMessage)
	}
	b.WriteString("Keys: [1/2/3] Tabs  [j/k] Navigate  [e] EXPLAIN selected  [c] Cancel PID  [r] Refresh  [q] Quit\n")
	return b.String()
}

// Run executes the interactive dashboard loop reading single keystrokes from in and rendering to out.
func Run(ctx context.Context, m *Model, in io.Reader, out io.Writer, refreshInterval time.Duration, act Actions) error {
	if refreshInterval <= 0 {
		refreshInterval = 3 * time.Second
	}
	fmt.Fprint(out, m.Render())

	keyCh := make(chan byte, 8)
	go func() {
		r := bufio.NewReader(in)
		for {
			b, err := r.ReadByte()
			if err != nil {
				close(keyCh)
				return
			}
			keyCh <- b
		}
	}()

	ticker := time.NewTicker(refreshInterval)
	defer ticker.Stop()

	for !m.Quit {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if m.PendingCancel == "" && act.Refresh != nil {
				if snap, err := act.Refresh(ctx); err == nil {
					m.Snap = snap
				}
				fmt.Fprint(out, m.Render())
			}
		case k, ok := <-keyCh:
			if !ok {
				return nil
			}
			if k == '\r' || k == '\n' {
				continue
			}
			m.HandleKey(ctx, k, act)
			if !m.Quit {
				fmt.Fprint(out, m.Render())
			}
		}
	}
	return nil
}
