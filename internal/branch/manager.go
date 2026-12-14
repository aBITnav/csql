package branch

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/aBITnav/csql/internal/gcp"
	"github.com/aBITnav/csql/internal/instance"
)

const (
	LabelEphemeral = "csql-ephemeral"
	LabelBranch    = "csql-branch"
	LabelSource    = "csql-source"
	LabelExpiresAt = "csql-expires-at"
)

// BranchInfo represents an ephemeral Cloud SQL clone managed by `csql branch`.
type BranchInfo struct {
	BranchName     string        `json:"branchName"`
	InstanceName   string        `json:"instanceName"`
	ConnectionName string        `json:"connectionName"`
	SourceInstance string        `json:"sourceInstance,omitempty"`
	Engine         string        `json:"engine"`
	Tier           string        `json:"tier"`
	State          string        `json:"state"`
	ExpiresAt      time.Time     `json:"expiresAt,omitempty"`
	Expired        bool          `json:"expired"`
	Remaining      string        `json:"remaining,omitempty"`
}

// CreateOptions configures a new Cloud SQL Fast Clone / PITR branch.
type CreateOptions struct {
	BranchName  string
	Source      instance.ConnectionName
	TTL         time.Duration // defaults to 4h
	Tier        string        // optional right-sized compute tier (e.g. db-custom-2-8192)
	PointInTime *time.Time    // optional PITR clone timestamp
	Wait        bool
}

// ReapResult reports expired ephemeral branches deleted (or candidate branches in --dry-run).
type ReapResult struct {
	DryRun  bool         `json:"dryRun"`
	Checked int          `json:"checked"`
	Reaped  []BranchInfo `json:"reaped"`
}

// Manager orchestrates ephemeral Cloud SQL Fast Clones and TTL auto-reaping.
type Manager struct {
	Client       gcp.AdminClient
	Now          func() time.Time
	PollInterval time.Duration
}

// NewManager creates a Branch Manager.
func NewManager(client gcp.AdminClient) *Manager {
	return &Manager{
		Client:       client,
		Now:          func() time.Time { return time.Now().UTC() },
		PollInterval: 3 * time.Second,
	}
}

var nonSlugRe = regexp.MustCompile(`[^a-z0-9-]+`)

// SanitizeBranchName normalizes a branch name (e.g. "feat/pr-42") into a valid GCP label & instance suffix.
func SanitizeBranchName(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = nonSlugRe.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	if len(s) > 40 {
		s = strings.TrimRight(s[:40], "-")
	}
	return s
}

// Create creates a Cloud SQL Fast Clone tagged with TTL metadata and optional compute right-sizing.
func (m *Manager) Create(ctx context.Context, opts CreateOptions) (BranchInfo, error) {
	slug := SanitizeBranchName(opts.BranchName)
	if slug == "" {
		return BranchInfo{}, fmt.Errorf("invalid branch name %q", opts.BranchName)
	}
	if opts.TTL <= 0 {
		opts.TTL = 4 * time.Hour
	}

	// Pre-flight check: fail fast if source instance has an active Cloud SQL control-plane op.
	if ops, err := m.Client.ListOperations(ctx, opts.Source, 5); err == nil {
		for _, op := range ops {
			st := strings.ToUpper(op.Status)
			if st == "RUNNING" || st == "PENDING" {
				return BranchInfo{}, fmt.Errorf("source instance %s has operation %s (%s) in progress — wait before cloning", opts.Source.String(), op.Name, op.OperationType)
			}
		}
	}

	dstName := fmt.Sprintf("csql-br-%s", slug)
	expires := m.Now().Add(opts.TTL).UTC()
	labels := map[string]string{
		LabelEphemeral: "true",
		LabelBranch:    slug,
		LabelSource:    SanitizeBranchName(opts.Source.Instance),
		LabelExpiresAt: strconv.FormatInt(expires.Unix(), 10),
	}

	op, err := m.Client.CloneInstance(ctx, opts.Source, gcp.CloneRequest{
		DestinationName: dstName,
		PointInTime:     opts.PointInTime,
		Labels:          labels,
		Tier:            opts.Tier,
	})
	if err != nil {
		return BranchInfo{}, err
	}
	if opts.Wait {
		if _, err := m.Client.WaitOperation(ctx, opts.Source.Project, op.Name, m.PollInterval); err != nil {
			return BranchInfo{}, err
		}
	}

	dstCN := instance.ConnectionName{
		Project:  opts.Source.Project,
		Region:   opts.Source.Region,
		Instance: dstName,
	}
	// Apply TTL labels and optional right-sized tier.
	patchOp, err := m.Client.PatchInstance(ctx, dstCN, opts.Tier, labels)
	if err != nil {
		return BranchInfo{}, fmt.Errorf("clone %s created, but labeling/right-sizing failed: %w", dstName, err)
	}
	if opts.Wait {
		if _, err := m.Client.WaitOperation(ctx, opts.Source.Project, patchOp.Name, m.PollInterval); err != nil {
			return BranchInfo{}, err
		}
	}

	return BranchInfo{
		BranchName:     slug,
		InstanceName:   dstName,
		ConnectionName: dstCN.String(),
		SourceInstance: opts.Source.Instance,
		Tier:           opts.Tier,
		State:          "RUNNABLE",
		ExpiresAt:      expires,
		Expired:        false,
		Remaining:      opts.TTL.Round(time.Minute).String(),
	}, nil
}

// List discovers all `csql-ephemeral=true` clones in a GCP project with live expiry status.
func (m *Manager) List(ctx context.Context, project string) ([]BranchInfo, error) {
	instances, err := m.Client.ListInstances(ctx, project)
	if err != nil {
		return nil, err
	}
	now := m.Now()
	var out []BranchInfo
	for _, inst := range instances {
		if inst.Labels[LabelEphemeral] != "true" {
			continue
		}
		bi := BranchInfo{
			BranchName:     inst.Labels[LabelBranch],
			InstanceName:   inst.Name,
			ConnectionName: inst.ConnectionName,
			SourceInstance: inst.Labels[LabelSource],
			Engine:         inst.DatabaseVersion,
			Tier:           inst.Tier,
			State:          inst.State,
		}
		if bi.BranchName == "" {
			bi.BranchName = strings.TrimPrefix(inst.Name, "csql-br-")
		}
		if rawExp := inst.Labels[LabelExpiresAt]; rawExp != "" {
			if sec, err := strconv.ParseInt(rawExp, 10, 64); err == nil {
				bi.ExpiresAt = time.Unix(sec, 0).UTC()
				rem := bi.ExpiresAt.Sub(now)
				if rem <= 0 {
					bi.Expired = true
					bi.Remaining = "EXPIRED"
				} else {
					bi.Remaining = rem.Round(time.Minute).String()
				}
			}
		}
		out = append(out, bi)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].BranchName < out[j].BranchName })
	return out, nil
}

// Destroy deletes a single ephemeral branch after verifying it carries the `csql-ephemeral=true` safety label.
func (m *Manager) Destroy(ctx context.Context, project, branchName string) (BranchInfo, error) {
	slug := SanitizeBranchName(branchName)
	branches, err := m.List(ctx, project)
	if err != nil {
		return BranchInfo{}, err
	}
	for _, b := range branches {
		if b.BranchName == slug || b.InstanceName == branchName {
			cn, err := instance.ParseConnectionName(b.ConnectionName)
			if err != nil {
				return BranchInfo{}, err
			}
			op, err := m.Client.DeleteInstance(ctx, cn)
			if err != nil {
				return BranchInfo{}, err
			}
			if _, err := m.Client.WaitOperation(ctx, project, op.Name, m.PollInterval); err != nil {
				return BranchInfo{}, err
			}
			return b, nil
		}
	}
	return BranchInfo{}, fmt.Errorf("ephemeral branch %q not found in project %q (safety: only instances labeled %s=true can be destroyed)", branchName, project, LabelEphemeral)
}

// Reap finds and deletes all expired ephemeral branches in a project (or reports them if dryRun is true).
func (m *Manager) Reap(ctx context.Context, project string, dryRun bool) (ReapResult, error) {
	branches, err := m.List(ctx, project)
	if err != nil {
		return ReapResult{}, err
	}
	res := ReapResult{
		DryRun:  dryRun,
		Checked: len(branches),
	}
	for _, b := range branches {
		if !b.Expired {
			continue
		}
		if !dryRun {
			cn, err := instance.ParseConnectionName(b.ConnectionName)
			if err != nil {
				return res, err
			}
			op, err := m.Client.DeleteInstance(ctx, cn)
			if err != nil {
				return res, err
			}
			if _, err := m.Client.WaitOperation(ctx, project, op.Name, m.PollInterval); err != nil {
				return res, err
			}
		}
		res.Reaped = append(res.Reaped, b)
	}
	return res, nil
}
