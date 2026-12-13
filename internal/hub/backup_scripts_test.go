package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
)

func TestScriptTemplatesCRUDAndPolicyHooks(t *testing.T) {
	tmp := t.TempDir()
	store, err := OpenStore(filepath.Join(tmp, "hub.db"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close()

	// Built-in templates should be seeded automatically
	ctx := context.Background()
	seeded, err := store.ListScriptTemplates(ctx)
	if err != nil {
		t.Fatalf("ListScriptTemplates: %v", err)
	}
	if len(seeded) < 5 {
		t.Fatalf("expected built-in script templates to be seeded, got %d", len(seeded))
	}

	srv, handler := NewServerComponents(ServerConfig{DataDir: tmp}, store, NewAgentManager(nil), nil)
	_ = srv

	// Setup admin user & login cookie
	setupBody, _ := json.Marshal(map[string]string{"username": "admin", "password": "strongpassword123"})
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/auth/setup", bytes.NewReader(setupBody)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("auth setup failed: %d %s", rec.Code, rec.Body.String())
	}
	cookies := rec.Result().Cookies()

	doReq := func(method, path string, body any) *httptest.ResponseRecorder {
		var rdr *bytes.Reader
		if body != nil {
			raw, _ := json.Marshal(body)
			rdr = bytes.NewReader(raw)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, path, rdr)
		req.Header.Set("Content-Type", "application/json")
		for _, c := range cookies {
			req.AddCookie(c)
		}
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		return rr
	}

	// Create custom script template
	createRes := doReq(http.MethodPost, "/api/v1/backup/scripts", map[string]any{
		"name":        "Custom PG Dump",
		"description": "Dumps to /backup",
		"category":    "postgres",
		"target":      "container",
		"shell":       "/bin/sh",
		"timeout_sec": 120,
		"params": []map[string]string{
			{"name": "DUMP_DIR", "default_value": "/backup"},
		},
		"script": "pg_dumpall > \"$DUMP_DIR/$PIERWARD_SERVICE_NAME.sql\"",
	})
	if createRes.Code != http.StatusCreated {
		t.Fatalf("create script template failed: %d %s", createRes.Code, createRes.Body.String())
	}
	var createdPayload struct {
		Script ScriptTemplateRecord `json:"script"`
	}
	if err := json.Unmarshal(createRes.Body.Bytes(), &createdPayload); err != nil {
		t.Fatal(err)
	}
	tmplID := createdPayload.Script.ID

	// Create agent, stack, target, and policy referencing the script template
	if err := store.UpsertAgent(ctx, AgentRecord{ID: "ag1", Name: "node1", Status: "online"}); err != nil {
		t.Fatal(err)
	}
	st, err := store.UpsertStack(ctx, StackRecord{
		Name:        "dbstack",
		AgentID:     "ag1",
		ComposeYAML: "services:\n  db_1:\n    image: postgres:16\n  db_2:\n    image: postgres:16\n",
	})
	if err != nil {
		t.Fatal(err)
	}
	tgt, err := store.UpsertBackupTarget(ctx, BackupTargetRecord{
		Name: "hub-local",
		Type: "hub",
		URI:  filepath.Join(tmp, "backups"),
	})
	if err != nil {
		t.Fatal(err)
	}

	pol, err := store.UpsertBackupPolicy(ctx, BackupPolicyRecord{
		StackID:  st.ID,
		TargetID: tgt.ID,
		Hooks: []BackupHookBinding{
			{
				ID:         "h1",
				TemplateID: tmplID,
				Phase:      "pre_backup",
				Service:    "db_1",
				Params:     map[string]string{"DUMP_DIR": "/custom-backup"},
				Enabled:    true,
			},
			{
				ID:         "h2",
				TemplateID: tmplID,
				Phase:      "pre_backup",
				Service:    "db_2",
				Enabled:    true,
			},
		},
		Enabled: true,
	})
	if err != nil {
		t.Fatalf("UpsertBackupPolicy: %v", err)
	}
	if len(pol.Hooks) != 2 {
		t.Fatalf("expected 2 policy hooks, got %d", len(pol.Hooks))
	}

	// Deleting a template in use must return 409 Conflict
	delInUse := doReq(http.MethodDelete, "/api/v1/backup/scripts/"+tmplID, nil)
	if delInUse.Code != http.StatusConflict {
		t.Fatalf("expected 409 when deleting in-use script template, got %d %s", delInUse.Code, delInUse.Body.String())
	}

	// Resolve hooks via server helper
	resolved, err := srv.resolvePolicyHooks(ctx, pol.Hooks)
	if err != nil {
		t.Fatalf("resolvePolicyHooks: %v", err)
	}
	if len(resolved) != 2 {
		t.Fatalf("expected 2 resolved hooks, got %d", len(resolved))
	}
	if resolved[0].Params["DUMP_DIR"] != "/custom-backup" || resolved[1].Params["DUMP_DIR"] != "/backup" {
		t.Fatalf("unexpected param override behavior: h1=%v h2=%v", resolved[0].Params, resolved[1].Params)
	}
}
