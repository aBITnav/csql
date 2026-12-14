package emulator

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// SeedInstance defines a simulated Cloud SQL instance served by the local offline emulator.
type SeedInstance struct {
	Project         string `json:"project"`
	Region          string `json:"region"`
	Name            string `json:"name"`
	DatabaseVersion string `json:"databaseVersion"`
	Tier            string `json:"tier"`
	PublicIP        string `json:"publicIP"`
	PrivateIP       string `json:"privateIP"`
	IAMAuth         bool              `json:"iamAuth"`
	BackupsEnabled  bool              `json:"backupsEnabled"`
	PITREnabled     bool              `json:"pitrEnabled"`
	Labels          map[string]string `json:"labels,omitempty"`
}

// Server implements an offline, in-memory Google Cloud SQL Admin API v1 emulator
// so teams can run CI tests for `csql ls`, `csql backup`, `csql ops`, `csql doctor`,
// and `csql run --verify-backup` without GCP credentials or network egress.
type Server struct {
	mu         sync.RWMutex
	instances  map[string]map[string]SeedInstance   // project -> name -> instance
	backups    map[string][]map[string]any          // project/name -> backups
	operations map[string]map[string]map[string]any // project -> opName -> op
	seq        atomic.Int64

	ln   net.Listener
	http *http.Server
}

// DefaultSeeds returns realistic Postgres + MySQL local emulator instances.
func DefaultSeeds(project string) []SeedInstance {
	if project == "" {
		project = "local-dev"
	}
	return []SeedInstance{
		{
			Project:         project,
			Region:          "us-central1",
			Name:            "dev-pg",
			DatabaseVersion: "POSTGRES_16",
			Tier:            "db-custom-2-8192",
			PublicIP:        "127.0.0.1",
			PrivateIP:       "10.0.0.10",
			IAMAuth:         true,
			BackupsEnabled:  true,
			PITREnabled:     true,
		},
		{
			Project:         project,
			Region:          "us-central1",
			Name:            "dev-mysql",
			DatabaseVersion: "MYSQL_8_4",
			Tier:            "db-custom-2-8192",
			PublicIP:        "127.0.0.1",
			PrivateIP:       "10.0.0.11",
			IAMAuth:         true,
			BackupsEnabled:  true,
			PITREnabled:     true,
		},
	}
}

// Start launches the local offline Cloud SQL Admin API emulator on bindAddr (e.g., "127.0.0.1:8099" or "127.0.0.1:0").
func Start(bindAddr string, seeds []SeedInstance) (*Server, error) {
	if bindAddr == "" {
		bindAddr = "127.0.0.1:8099"
	}
	s := &Server{
		instances:  make(map[string]map[string]SeedInstance),
		backups:    make(map[string][]map[string]any),
		operations: make(map[string]map[string]map[string]any),
	}

	now := time.Now().UTC()
	for _, seed := range seeds {
		if s.instances[seed.Project] == nil {
			s.instances[seed.Project] = make(map[string]SeedInstance)
		}
		s.instances[seed.Project][seed.Name] = seed
		key := seed.Project + "/" + seed.Name
		id := s.seq.Add(1)
		s.backups[key] = []map[string]any{
			{
				"id":          strconv.FormatInt(id, 10),
				"status":      "SUCCESSFUL",
				"type":        "AUTOMATED",
				"description": "emulator automated backup",
				"startTime":   now.Add(-2 * time.Hour).Format(time.RFC3339),
				"endTime":     now.Add(-115 * time.Minute).Format(time.RFC3339),
				"location":    seed.Region,
			},
		}
		if s.operations[seed.Project] == nil {
			s.operations[seed.Project] = make(map[string]map[string]any)
		}
		opName := fmt.Sprintf("op-emu-%d", id)
		s.operations[seed.Project][opName] = map[string]any{
			"name":          opName,
			"operationType": "BACKUP_VOLUME",
			"status":        "DONE",
			"targetId":      seed.Name,
			"insertTime":    now.Add(-2 * time.Hour).Format(time.RFC3339),
			"startTime":     now.Add(-2 * time.Hour).Format(time.RFC3339),
			"endTime":       now.Add(-115 * time.Minute).Format(time.RFC3339),
			"user":          "emulator@local",
		}
	}

	ln, err := net.Listen("tcp", bindAddr)
	if err != nil {
		return nil, fmt.Errorf("binding emulator on %s: %w", bindAddr, err)
	}
	s.ln = ln
	s.http = &http.Server{
		Handler:           s.routes(),
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		_ = s.http.Serve(ln)
	}()
	return s, nil
}

// URL returns the base HTTP endpoint (pass via CSQL_ADMIN_ENDPOINT to csql).
func (s *Server) URL() string {
	return "http://" + s.ln.Addr().String()
}

// Close shuts down the emulator cleanly.
func (s *Server) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return s.http.Shutdown(ctx)
}

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "emulator": "csql"})
	})
	mux.HandleFunc("/v1/projects/", s.handleV1Projects)
	mux.HandleFunc("/v2/entries:list", s.handleV2LogEntriesList)
	return mux
}

func (s *Server) handleV2LogEntriesList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST required"})
		return
	}
	now := time.Now().UTC()
	writeJSON(w, http.StatusOK, map[string]any{
		"entries": []map[string]any{
			{
				"timestamp":   now.Add(-2 * time.Minute).Format(time.RFC3339),
				"severity":    "ERROR",
				"logName":     "projects/local-dev/logs/cloudsql.googleapis.com%2Fpostgres.log",
				"textPayload": "FATAL: sorry, too many clients already",
			},
			{
				"timestamp":   now.Add(-5 * time.Minute).Format(time.RFC3339),
				"severity":    "WARNING",
				"logName":     "projects/local-dev/logs/cloudsql.googleapis.com%2Fpostgres.log",
				"textPayload": "LOG: duration: 1420.512 ms  statement: SELECT * FROM orders WHERE status = 'PENDING'",
			},
			{
				"timestamp":   now.Add(-8 * time.Minute).Format(time.RFC3339),
				"severity":    "INFO",
				"logName":     "projects/local-dev/logs/cloudsql.googleapis.com%2Fpostgres.log",
				"textPayload": "LOG: checkpoint complete: wrote 128 buffers (0.8%)",
			},
		},
	})
}

func (s *Server) handleV1Projects(w http.ResponseWriter, r *http.Request) {
	// Parse /v1/projects/{project}/...
	rest := strings.TrimPrefix(r.URL.Path, "/v1/projects/")
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) < 2 {
		http.NotFound(w, r)
		return
	}
	project := parts[0]

	switch {
	case len(parts) == 2 && parts[1] == "instances" && r.Method == http.MethodGet:
		s.handleListInstances(w, project)
	case len(parts) == 3 && parts[1] == "instances" && r.Method == http.MethodGet:
		s.handleGetInstance(w, project, parts[2])
	case len(parts) == 3 && parts[1] == "instances" && r.Method == http.MethodPatch:
		s.handlePatchInstance(w, r, project, parts[2])
	case len(parts) == 3 && parts[1] == "instances" && r.Method == http.MethodDelete:
		s.handleDeleteInstance(w, project, parts[2])
	case len(parts) == 4 && parts[1] == "instances" && parts[3] == "clone" && r.Method == http.MethodPost:
		s.handleCloneInstance(w, r, project, parts[2])
	case len(parts) == 4 && parts[1] == "instances" && parts[3] == "users" && r.Method == http.MethodPost:
		s.handleCreateUser(w, r, project, parts[2])
	case len(parts) == 4 && parts[1] == "instances" && parts[3] == "backupRuns" && r.Method == http.MethodGet:
		s.handleListBackups(w, project, parts[2])
	case len(parts) == 4 && parts[1] == "instances" && parts[3] == "backupRuns" && r.Method == http.MethodPost:
		s.handleInsertBackup(w, r, project, parts[2])
	case len(parts) == 2 && parts[1] == "operations" && r.Method == http.MethodGet:
		s.handleListOperations(w, project, r.URL.Query().Get("instance"))
	case len(parts) == 3 && parts[1] == "operations" && r.Method == http.MethodGet:
		s.handleGetOperation(w, project, parts[2])
	default:
		http.NotFound(w, r)
	}
}

func (s *Server) handleListInstances(w http.ResponseWriter, project string) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var items []map[string]any
	for _, seed := range s.instances[project] {
		items = append(items, toSQLAdminInstance(seed))
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleGetInstance(w http.ResponseWriter, project, name string) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	seed, ok := s.instances[project][name]
	if !ok {
		http.NotFound(w, rNil())
		return
	}
	writeJSON(w, http.StatusOK, toSQLAdminInstance(seed))
}

func (s *Server) handleCloneInstance(w http.ResponseWriter, r *http.Request, project, srcName string) {
	var body struct {
		CloneContext struct {
			DestinationInstanceName string `json:"destinationInstanceName"`
		} `json:"cloneContext"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	dst := strings.TrimSpace(body.CloneContext.DestinationInstanceName)
	if dst == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "destinationInstanceName is required"})
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	src, ok := s.instances[project][srcName]
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "source instance not found"})
		return
	}
	cloned := src
	cloned.Name = dst
	cloned.Labels = make(map[string]string)
	s.instances[project][dst] = cloned

	op := s.recordOpLocked(project, dst, "CLONE")
	writeJSON(w, http.StatusOK, op)
}

func (s *Server) handlePatchInstance(w http.ResponseWriter, r *http.Request, project, name string) {
	var body struct {
		Settings struct {
			Tier       string            `json:"tier"`
			UserLabels map[string]string `json:"userLabels"`
		} `json:"settings"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)

	s.mu.Lock()
	defer s.mu.Unlock()
	inst, ok := s.instances[project][name]
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "instance not found"})
		return
	}
	if body.Settings.Tier != "" {
		inst.Tier = body.Settings.Tier
	}
	if len(body.Settings.UserLabels) > 0 {
		if inst.Labels == nil {
			inst.Labels = make(map[string]string)
		}
		for k, v := range body.Settings.UserLabels {
			inst.Labels[k] = v
		}
	}
	s.instances[project][name] = inst
	op := s.recordOpLocked(project, name, "UPDATE")
	writeJSON(w, http.StatusOK, op)
}

func (s *Server) handleDeleteInstance(w http.ResponseWriter, project, name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.instances[project][name]; !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "instance not found"})
		return
	}
	delete(s.instances[project], name)
	op := s.recordOpLocked(project, name, "DELETE")
	writeJSON(w, http.StatusOK, op)
}

func (s *Server) handleCreateUser(w http.ResponseWriter, r *http.Request, project, name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.instances[project][name]; !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "instance not found"})
		return
	}
	op := s.recordOpLocked(project, name, "CREATE_USER")
	writeJSON(w, http.StatusOK, op)
}

func (s *Server) recordOpLocked(project, target, opType string) map[string]any {
	id := s.seq.Add(1)
	now := time.Now().UTC().Format(time.RFC3339)
	if s.operations[project] == nil {
		s.operations[project] = make(map[string]map[string]any)
	}
	opName := fmt.Sprintf("op-emu-%d", id)
	op := map[string]any{
		"name":          opName,
		"operationType": opType,
		"status":        "DONE",
		"targetId":      target,
		"insertTime":    now,
		"startTime":     now,
		"endTime":       now,
		"user":          "emulator@local",
	}
	s.operations[project][opName] = op
	return op
}

func (s *Server) handleListBackups(w http.ResponseWriter, project, name string) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	items := s.backups[project+"/"+name]
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleInsertBackup(w http.ResponseWriter, r *http.Request, project, name string) {
	var body struct {
		Description string `json:"description"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	if body.Description == "" {
		body.Description = "emulator on-demand backup"
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	id := s.seq.Add(1)
	now := time.Now().UTC().Format(time.RFC3339)
	key := project + "/" + name
	s.backups[key] = append([]map[string]any{
		{
			"id":          strconv.FormatInt(id, 10),
			"status":      "SUCCESSFUL",
			"type":        "ON_DEMAND",
			"description": body.Description,
			"startTime":   now,
			"endTime":     now,
		},
	}, s.backups[key]...)

	if s.operations[project] == nil {
		s.operations[project] = make(map[string]map[string]any)
	}
	opName := fmt.Sprintf("op-emu-%d", id)
	op := map[string]any{
		"name":          opName,
		"operationType": "BACKUP_VOLUME",
		"status":        "DONE",
		"targetId":      name,
		"insertTime":    now,
		"startTime":     now,
		"endTime":       now,
		"user":          "emulator@local",
	}
	s.operations[project][opName] = op
	writeJSON(w, http.StatusOK, op)
}

func (s *Server) handleListOperations(w http.ResponseWriter, project, instFilter string) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var items []map[string]any
	for _, op := range s.operations[project] {
		if instFilter != "" && op["targetId"] != instFilter {
			continue
		}
		items = append(items, op)
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleGetOperation(w http.ResponseWriter, project, opName string) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	op, ok := s.operations[project][opName]
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "operation not found"})
		return
	}
	writeJSON(w, http.StatusOK, op)
}

func toSQLAdminInstance(seed SeedInstance) map[string]any {
	flags := []map[string]string{}
	if seed.IAMAuth {
		flags = append(flags, map[string]string{"name": "cloudsql.iam_authentication", "value": "on"})
	}
	ips := []map[string]string{}
	if seed.PublicIP != "" {
		ips = append(ips, map[string]string{"type": "PRIMARY", "ipAddress": seed.PublicIP})
	}
	if seed.PrivateIP != "" {
		ips = append(ips, map[string]string{"type": "PRIVATE", "ipAddress": seed.PrivateIP})
	}
	return map[string]any{
		"connectionName":  fmt.Sprintf("%s:%s:%s", seed.Project, seed.Region, seed.Name),
		"project":         seed.Project,
		"region":          seed.Region,
		"name":            seed.Name,
		"databaseVersion": seed.DatabaseVersion,
		"state":           "RUNNABLE",
		"ipAddresses":     ips,
		"settings": map[string]any{
			"tier":              seed.Tier,
			"availabilityType":  "REGIONAL",
			"dataDiskSizeGb":    "100",
			"dataDiskType":      "PD_SSD",
			"storageAutoResize": true,
			"userLabels":        seed.Labels,
			"ipConfiguration": map[string]any{
				"requireSsl": true,
				"sslMode":    "TRUSTED_CLIENT_CERTIFICATE_REQUIRED",
			},
			"backupConfiguration": map[string]any{
				"enabled":                    seed.BackupsEnabled,
				"pointInTimeRecoveryEnabled": seed.PITREnabled,
				"transactionLogRetentionDays": 7,
				"backupRetentionSettings":    map[string]any{"retainedBackups": 14},
			},
			"databaseFlags": flags,
		},
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func rNil() *http.Request {
	req, _ := http.NewRequest(http.MethodGet, "/", nil)
	return req
}
