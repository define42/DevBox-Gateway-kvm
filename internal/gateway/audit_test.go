package gateway

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func auditDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	return dir
}

func testAuditLog(t *testing.T, dir string, writer io.Writer, limit int64) *auditLog {
	t.Helper()
	a, err := openAuditLog(dir, writer, limit)
	if err != nil {
		t.Fatal(err)
	}

	return a
}

func decodeAudit(t *testing.T, data []byte, secrets ...string) []auditEvent {
	t.Helper()
	for _, secret := range secrets {
		if secret != "" && bytes.Contains(data, []byte(secret)) {
			t.Fatal("audit record contains a secret")
		}
	}
	var records []auditEvent
	for line := range bytes.SplitSeq(bytes.TrimSpace(data), []byte("\n")) {
		var event auditEvent
		if err := json.Unmarshal(line, &event); err != nil || event.Event == "" || event.At.IsZero() {
			t.Fatal("malformed audit event")
		}
		records = append(records, event)
	}

	return records
}

func TestAuditSignInAndRestart(t *testing.T) {
	t.Parallel()
	dir := auditDir(t)
	var mirror bytes.Buffer
	s, invite := passkeyServer(t)
	s.audit = testAuditLog(t, dir, &mirror, auditMaxBytes)
	key := passkeyEnrollAdmin(t, s, invite)
	cookie, options := passkeyBegin(t, s, "login", "", "", nil)
	signature := key.assertion(t, options.PublicKey.Challenge, testRelyingPartyOrigin, verifiedPasskey, 1)
	_, r := passkeyFinish(t, s, signature, cookie)
	defer r.Body.Close()
	session := passkeyCookie(t, r, sessionCookie)
	repeated := passkeyPost(t, s, "finish", signature, http.StatusUnauthorized, "", cookie)
	defer repeated.Body.Close()
	if err := s.audit.close(); err != nil {
		t.Fatal(err)
	}
	server, _, raw, sess := adminFixture(t)
	server.audit = testAuditLog(t, dir, &mirror, auditMaxBytes)
	result := webRequest(server, http.MethodPost, "/admin/vms/foreign/start", raw, url.Values{"csrf": {sess.csrf}})
	if result.Code != http.StatusSeeOther {
		t.Fatal("unable to start desktop")
	}
	if err := server.audit.close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, auditFilename))
	if err != nil || !bytes.Equal(data, mirror.Bytes()) {
		t.Fatalf("audit output did not survive restart: %v", err)
	}
	records := decodeAudit(t, data, invite, cookie.Value, options.PublicKey.Challenge, session.Value, raw, sess.csrf)
	if len(records) != 5 || records[0].Event != "webauthn.enroll" || records[2].Event != "webauthn.login" ||
		records[2].Outcome != "success" || records[2].Actor == "" || records[2].Peer != "127.0.0.1" ||
		records[3].Outcome != "failure" || records[4].Event != "admin.vm.start" || records[4].Actor != sess.subject {
		t.Error("missing authentication or administrative audit records")
	}
}

func TestAuditLimitsAndRotation(t *testing.T) {
	t.Parallel()
	dir := auditDir(t)
	var mirror bytes.Buffer
	const size = 200
	a := testAuditLog(t, dir, &mirror, size)
	for range 50 {
		a.record(auditEvent{Event: "rdp.login", Outcome: "failure"})
		a.count(auditRDPLimit)
	}
	a.record(auditEvent{Event: "webauthn.login", Outcome: "success"})
	if err := a.close(); err != nil {
		t.Fatal(err)
	}
	records := decodeAudit(t, mirror.Bytes())
	if len(records) != auditFailuresPerSecond+3 || records[auditFailuresPerSecond].Outcome != "success" ||
		records[len(records)-2].Event != "rdp.limited" || records[len(records)-2].Count != 50 ||
		records[len(records)-1].Count != 50-auditFailuresPerSecond {
		t.Error("failure burst was not aggregated correctly")
	}
	for _, name := range []string{auditFilename, auditFilename + ".1"} {
		path := filepath.Join(dir, name)
		info, err := os.Lstat(path)
		if err != nil || info.Size() > size || !validAuditFile(info) {
			t.Fatalf("invalid rotated audit file: %v", err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		decodeAudit(t, data)
	}
}

func TestAuditRejectsUnsafeFiles(t *testing.T) {
	t.Parallel()
	for _, create := range []func(string, string) error{os.Symlink, os.Link} {
		dir := auditDir(t)
		other := filepath.Join(dir, "other")
		if err := os.WriteFile(other, []byte("protected"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := create(other, filepath.Join(dir, auditFilename)); err != nil {
			t.Fatal(err)
		}
		if a, err := openAuditLog(dir, io.Discard, auditMaxBytes); err == nil {
			_ = a.close()
			t.Fatal("unsafe link accepted")
		}
	}
}

func checkRDPAudit(t *testing.T, data []byte, secrets []string, valid bool) {
	t.Helper()
	records := decodeAudit(t, data, secrets...)
	if len(records) == 0 || records[0].Event != "rdp.login" || records[0].Actor == "" ||
		records[0].Peer != "127.0.0.1" || records[0].Target != "mine" {
		t.Fatal("missing audit information for the RDP attempt")
	}
	if valid {
		if len(records) != 2 || records[0].Outcome != "success" || records[1].Outcome != "closed" ||
			records[1].Event != "rdp.session" || records[0].Attempt != records[1].Attempt {
			t.Error("missing correlated RDP session start and close")
		}
	} else if len(records) != 1 || records[0].Outcome != "failure" {
		t.Error("incorrect RDP password failure audit")
	}
}

func TestAuditQueueOverflow(t *testing.T) {
	t.Parallel()
	// Hold the writer back to simulate a blocked output, then let it drain.
	a := &auditLog{events: make(chan auditEvent, 1), done: make(chan error, 1)}
	a.record(auditEvent{Event: "session.logout", Outcome: "success"})
	for range 200 {
		a.record(auditEvent{Event: "session.logout", Outcome: "success"})
	}
	var mirror bytes.Buffer
	w := &auditWriter{path: filepath.Join(auditDir(t), auditFilename), mirror: &mirror, limit: auditMaxBytes}
	go a.run(w)
	if err := a.close(); err != nil {
		t.Fatal(err)
	}
	records := decodeAudit(t, mirror.Bytes())
	if len(records) != 2 || records[1].Event != "audit.dropped" || records[1].Count != 200 {
		t.Fatal("expected a single queue overflow summary after recovery")
	}
}

func TestAuditOutputFailureAndRecovery(t *testing.T) {
	t.Parallel()
	dir := auditDir(t)
	path := filepath.Join(dir, auditFilename)
	if err := os.WriteFile(path, []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path+".1", 0o700); err != nil {
		t.Fatal(err)
	}
	var mirror bytes.Buffer
	w := &auditWriter{path: path, mirror: &mirror, limit: auditMaxBytes}
	event := auditEvent{Event: "rdp.login", Outcome: "failure", At: time.Now().UTC()}
	w.write(event)
	if !w.failed || mirror.Len() == 0 {
		t.Fatal("local rotation failure did not preserve service log output")
	}
	if err := os.Rename(path+".1", path+".aside"); err != nil {
		t.Fatal(err)
	}
	event.Outcome = "success"
	w.write(event)
	if err := w.close(); err != nil || w.failed {
		t.Fatalf("audit output did not recover: %v", err)
	}
	archive, err := os.ReadFile(path + ".1")
	if err != nil || string(archive) != "partial" {
		t.Fatal("partial line not preserved separately")
	}
	active, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	records := decodeAudit(t, active)
	if len(records) != 1 || records[0].Outcome != "success" || len(decodeAudit(t, mirror.Bytes())) != 2 {
		t.Fatal("incorrect audit records after recovery")
	}
}

func TestAuditRejectsInvalidLogDestination(t *testing.T) {
	t.Parallel()
	dir := auditDir(t)
	if err := os.Mkdir(filepath.Join(dir, auditFilename), 0o700); err != nil {
		t.Fatal(err)
	}
	s := &Server{config: Config{Backend: &Manager{config: ManagerConfig{DataDir: dir}}}}
	if err := s.startAudit(); err == nil {
		_ = s.audit.close()
		t.Fatal("accepted a non-writable audit destination")
	}
}

func TestAuditRateLimitSummaries(t *testing.T) {
	t.Parallel()
	s, _ := passkeyServer(t)
	var mirror bytes.Buffer
	s.audit = testAuditLog(t, auditDir(t), &mirror, auditMaxBytes)
	secret := "unknown-untrusted-action"
	payload := passkeyJSON(t, webAuthnRequest{Action: secret})
	response := passkeyPost(t, s, "begin", payload, http.StatusUnauthorized, "")
	defer response.Body.Close()
	for range 9 {
		if !s.store.allowLogin("127.0.0.1") {
			t.Fatal("unexpected initial limit")
		}
	}
	response = passkeyPost(t, s, "begin", payload, http.StatusTooManyRequests, "")
	defer response.Body.Close()
	creds := rdpCredentials{Username: "unknown-user", Password: "unknown-password"}
	if err := s.authenticateRDP(t.Context(), "127.0.0.1", browserSession{}, "", creds); err == nil {
		t.Fatal("unexpected authentication")
	}
	s.audit.count(auditAdmission)
	if err := s.audit.close(); err != nil {
		t.Fatal(err)
	}
	records := decodeAudit(t, mirror.Bytes(), secret, creds.Username, creds.Password)
	if len(records) != 5 {
		t.Fatalf("unexpected number of records %d", len(records))
	}
	for i, name := range []string{"admission.rejected", "webauthn.limited", "rdp.limited"} {
		record := records[i+2]
		if record.Event != name || record.Count != 1 || record.Outcome != "summary" {
			t.Errorf("missing %s summary", name)
		}
	}
}
