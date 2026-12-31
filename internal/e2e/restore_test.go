//go:build integration

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/attachment"
	"github.com/acme/ontology/internal/recovery"
)

// maxLoss is what docs/backup-and-restore.md promises.
const maxLoss = 5 * time.Minute

// TestRestoreFromBackups runs a platform on docker-compose.backup.yaml and restores it as docs/backup-and-restore.md
// says: to a time before a mistake, and after its databases and attachments were lost while people worked.
func TestRestoreFromBackups(t *testing.T) {
	if os.Getenv("ONTO_TEST_BACKUPS") == "" {
		t.Skip("ONTO_TEST_BACKUPS not set; the test starts containers with docker compose")
	}
	b := startBackedUp(t)
	b.p = startPlatformOn(t, b.infrastructure())
	p := b.p
	if res := p.apply(t, "alice", "mro", "assignWorkOrder", map[string]any{"workOrder": "WO-20261201-0001", "technician": "engineer_li", "note": "night shift"}); res["status"] != "COMMITTED" {
		t.Fatalf("assignWorkOrder = %v", res)
	}
	b.certificate = p.attach(t, "KE-001", "the certificate of 2026")
	b.compose(t, "restart", "attachments-backup") // which copies at once

	b.drill(t)
	b.undoMistake(t)
	b.recoverFromLoss(t)
}

// backedUp is the infrastructure of a platform, with backups.
type backedUp struct {
	p           *platform
	project     string
	env         map[string]string
	dsn         string
	sources     string
	certificate string // an attachment
}

func startBackedUp(t *testing.T) *backedUp {
	t.Helper()
	port := func() string { _, port, _ := strings.Cut(freeAddress(t), ":"); return port }
	b := &backedUp{project: "ontology-restore-test-" + strconv.FormatInt(time.Now().Unix(), 36), env: map[string]string{
		"ONTO_PG_PORT": port(), "ONTO_FGA_PORT": port(), "ONTO_S3_PORT": port(), "ONTO_S3_CONSOLE_PORT": port(), "ONTO_BACKUP_STORE_PORT": port()}}
	b.dsn = "postgres://onto:onto@127.0.0.1:" + b.env["ONTO_PG_PORT"] + "/ontology?sslmode=disable"
	t.Cleanup(func() {
		if t.Failed() {
			out, _ := b.command(context.Background(), "logs", "--tail", "40", "postgres", "postgres-backup", "attachments-backup").CombinedOutput()
			t.Logf("%s", out)
		}
		if out, err := b.command(context.Background(), "down", "-v", "--remove-orphans").CombinedOutput(); err != nil {
			t.Errorf("docker compose down: %v\n%s", err, out)
		}
	})
	b.compose(t, "build", "postgres")
	b.compose(t, "up", "-d", "--wait", "postgres", "openfga", "rustfs", "postgres-backup")
	files := b.files()
	eventually(t, "the bucket of the attachments", func() bool { return files.EnsureBucket(t.Context()) == nil })
	b.compose(t, "up", "-d", "--wait", "attachments-backup")

	// The external systems do not share the fate of the platform.
	name, address := b.project+"-sources", freeAddress(t)
	run(t, "docker", "run", "-d", "--name", name, "-p", address+":5432", "-e", "POSTGRES_USER=onto", "-e", "POSTGRES_PASSWORD=onto", "ontology-postgres:19-3.7-pgvector-pgbackrest")
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", "-v", name).Run() })
	b.sources = "postgres://onto:onto@" + address + "/onto?sslmode=disable"
	eventually(t, "the external databases", func() bool {
		conn, err := pgx.Connect(t.Context(), b.sources)
		if err == nil {
			err = conn.Close(t.Context())
		}
		return err == nil
	})
	return b
}

func run(t *testing.T, name string, args ...string) string {
	t.Helper()
	return output(t, exec.CommandContext(t.Context(), name, args...))
}

func output(t *testing.T, cmd *exec.Cmd) string {
	t.Helper()
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("%s: %v\n%s%s", strings.Join(cmd.Args, " "), err, stdout.String(), stderr.String())
	}
	return stdout.String()
}

func (b *backedUp) command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "docker", append([]string{"compose", "-p", b.project, "-f", "docker-compose.dev.yaml", "-f", "docker-compose.backup.yaml"}, args...)...)
	cmd.Dir, cmd.Env = repo, os.Environ()
	for k, v := range b.env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	return cmd
}

func (b *backedUp) compose(t *testing.T, args ...string) string {
	t.Helper()
	began := time.Now()
	out := output(t, b.command(t.Context(), args...))
	if took := time.Since(began); took > 5*time.Second {
		t.Logf("docker compose %s: %s", strings.Join(args, " "), took.Round(time.Second))
	}
	return out
}

// files is the object store of the platform.
func (b *backedUp) files() *attachment.S3Client {
	return &attachment.S3Client{Endpoint: "http://127.0.0.1:" + b.env["ONTO_S3_PORT"], Bucket: "ontology-attachments",
		AccessKeyID: "onto", SecretAccessKey: "ontorustfssecret", PathStyle: true}
}

func (b *backedUp) infrastructure() infrastructure {
	s3 := b.files()
	return infrastructure{dsn: b.dsn, sources: b.sources, fga: "http://127.0.0.1:" + b.env["ONTO_FGA_PORT"], env: map[string]string{
		"ONTO_S3_ENDPOINT": s3.Endpoint, "ONTO_S3_BUCKET": s3.Bucket, "ONTO_S3_ACCESS_KEY": s3.AccessKeyID, "ONTO_S3_SECRET_KEY": s3.SecretAccessKey}}
}

// query reads one value from the database of the platform.
func query[T any](t *testing.T, dsn, sql string, args ...any) (out T) {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(t.Context())
	if err := conn.QueryRow(t.Context(), sql, args...).Scan(&out); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return out
}

func (p *platform) stopServices(t *testing.T) {
	t.Helper()
	for _, s := range slices.Backward(p.running) {
		s.stop(t)
	}
}

// startAgain starts the services that stopServices stopped.
func (p *platform) startAgain(t *testing.T) {
	t.Helper()
	stopped := p.running
	p.running = nil
	for _, s := range stopped {
		p.start(t, s.service, s.env)
		if p.url[s.service] != "" {
			p.ready(t, s.service)
		}
	}
}

// recovery runs a command of recovery and returns what it printed. check fails if there are problems.
func (p *platform) recovery(t *testing.T, what string, out any) error {
	t.Helper()
	cmd := p.command("recovery", map[string]string{"ONTO_IAM_MASTER_KEY": masterKey}, what)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if jerr := json.Unmarshal(stdout.Bytes(), out); jerr != nil {
		t.Fatalf("recovery %s: %v, %v\n%s%s", what, err, jerr, stdout.String(), stderr.String())
	}
	return err
}

// attach uploads a file and binds it to an entry of the knowledge base.
func (p *platform) attach(t *testing.T, entry, content string) string {
	t.Helper()
	res := p.must(t, "kb_admin_zhao", http.MethodPost, "query-service", "/api/v1/ontologies/enterprise_agent/attachments/upload",
		map[string]any{"filename": "certificate.txt", "contentType": "text/plain", "sizeBytes": len(content)})
	req, err := http.NewRequestWithContext(t.Context(), res["method"].(string), res["uploadUrl"].(string), strings.NewReader(content))
	if err != nil {
		t.Fatal(err)
	}
	headers, _ := res["headers"].(map[string]any)
	for k, v := range headers {
		req.Header.Set(k, fmt.Sprint(v))
	}
	put, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer put.Body.Close()
	if put.StatusCode != http.StatusOK {
		t.Fatalf("upload = %s %s", put.Status, must(io.ReadAll(put.Body)))
	}
	id := res["attachmentId"].(string)
	p.apply(t, "kb_admin_zhao", "enterprise_agent", "bindKnowledgeSourceAttachment", map[string]any{"entry": entry, "attachmentId": id})
	return id
}

// download returns the content of an attachment.
func (p *platform) download(t *testing.T, id string) string {
	t.Helper()
	res := p.must(t, "kb_admin_zhao", http.MethodGet, "query-service", "/api/v1/ontologies/enterprise_agent/attachments/"+id+"/download", nil)
	got, err := http.Get(res["downloadUrl"].(string))
	if err != nil {
		t.Fatal(err)
	}
	defer got.Body.Close()
	return string(must(io.ReadAll(got.Body)))
}

// seen is what people with different permissions see.
func (p *platform) seen(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, v := range []struct{ user, ontology, objectType string }{
		{"alice", "mro", "Aircraft"}, {"alice", "mro", "WorkOrder"}, {"bob", "mro", "WorkOrder"}, {"ops_wang", "supply_chain", "SupplyOrder"},
		{"finance_zhang", "enterprise_agent", "ReconciliationItem"}, {"sales_li", "enterprise_agent", "ReconciliationItem"},
		{"reviewer_chen", "enterprise_agent", "WorkbenchTask"}, {"kb_admin_zhao", "enterprise_agent", "KnowledgeEntry"},
	} {
		out[v.user+" "+v.objectType] = string(must(json.Marshal(p.objects(t, v.user, v.ontology, v.objectType, nil))))
	}
	return out
}

func sameView(t *testing.T, got, want map[string]string) {
	t.Helper()
	for what := range want {
		if got[what] != want[what] {
			t.Errorf("%s\n%s\nbefore:\n%s", what, got[what], want[what])
		}
	}
}

// report adds an open work order to the external maintenance system.
func (p *platform) report(t *testing.T, id string) {
	t.Helper()
	p.external(t, "MRO_DB", `INSERT INTO public.work_orders SELECT * FROM jsonb_populate_record((SELECT w FROM public.work_orders w WHERE work_order_id = 'WO-20261201-0001'),
		jsonb_build_object('work_order_id', $1::text, 'status', 'OPEN'))`, id)
}

func (p *platform) review(t *testing.T, note string) {
	t.Helper()
	p.apply(t, "reviewer_chen", "enterprise_agent", "reviewReconciliationItem", map[string]any{"item": "REC-P001", "decision": "CONFIRMED", "dispositionNote": note})
}

// drill restores the backups elsewhere while the platform goes on.
func (b *backedUp) drill(t *testing.T) {
	// The script takes the command from the image of the platform, which would take minutes to build.
	dir, image := t.TempDir(), b.project+"-recovery"
	build := exec.CommandContext(t.Context(), "go", "build", "-buildvcs=false", "-o", filepath.Join(dir, "recovery"), "./cmd/recovery")
	build.Dir, build.Env = repo, append(os.Environ(), "CGO_ENABLED=0")
	output(t, build)
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM scratch\nCOPY recovery /usr/local/bin/recovery\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run(t, "docker", "build", "-q", "-t", image, dir)
	t.Cleanup(func() { _ = exec.Command("docker", "rmi", image).Run() })

	before := query[string](t, b.dsn, `SELECT timeline_id::text FROM pg_control_checkpoint()`)
	cmd := exec.CommandContext(t.Context(), "deploy/backup/restore-drill.sh")
	cmd.Dir, cmd.Env = repo, append(os.Environ(), "ONTO_BACKUP_STORE_PORT="+b.env["ONTO_BACKUP_STORE_PORT"], "ONTO_PLATFORM_IMAGE="+image,
		"ONTO_RECOVERY_DSN=postgres://onto:onto@postgres:5432/e2e_platform?sslmode=disable", "ONTO_FGA_STORE_ID="+b.p.env["ONTO_FGA_STORE_ID"],
		"ONTO_IAM_MASTER_KEY="+masterKey, "ONTO_SECRETS_MASTER_KEY="+masterKey)
	// Until the archive has what was done so far, the copy has no platform yet.
	b.waitForArchive(t)
	out := output(t, cmd)
	t.Logf("%s", out)
	for _, want := range []string{"restored in ", `"problems": []`, `"bound": 1`, `"missing": 0`} {
		if !strings.Contains(out, want) {
			t.Errorf("the drill did not print %q", want)
		}
	}
	if strings.Contains(out, "permissions: ") || strings.Contains(out, "MASTER_KEY") {
		t.Error("the drill did not check everything")
	}
	if after := query[string](t, b.dsn, `SELECT timeline_id::text FROM pg_control_checkpoint()`); after != before {
		t.Errorf("the timeline went from %s to %s", before, after)
	}
	b.compose(t, "exec", "-T", "postgres-backup", "postgres-backup", "status")
	if archived := b.compose(t, "exec", "-T", "postgres-backup", "sh", "-c", "pgbackrest --stanza=ontology repo-ls archive/ontology/19-1"); strings.Contains(archived, "00000002") {
		t.Errorf("the drill wrote into the archive: %s", archived)
	}
}

// waitForArchive waits until everything that has been done is in the archive.
func (b *backedUp) waitForArchive(t *testing.T) {
	t.Helper()
	// Without any write since the last switch, which a backup also makes, pg_switch_wal returns the start of the segment
	// in use. That one is not archived for another minute, so take the segment before this position.
	segment := query[string](t, b.dsn, `SELECT pg_walfile_name(pg_switch_wal() - 1::numeric)`)
	eventually(t, "the archive", func() bool {
		return query[bool](t, b.dsn, `SELECT COALESCE(last_archived_wal >= $1, false) FROM pg_stat_archiver`, segment)
	})
}

// undoMistake takes the databases back to a moment.
func (b *backedUp) undoMistake(t *testing.T) {
	p := b.p
	p.review(t, "before the mistake")
	want, moment := p.seen(t), query[string](t, b.dsn, `SELECT clock_timestamp()::text`)
	conn, err := pgx.Connect(t.Context(), p.env["ONTO_DB_DSN"])
	if err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{`DROP TABLE obj.mro__work_order CASCADE`, `DELETE FROM iam."user" WHERE username = 'alice'`, `DELETE FROM authz.derived_tuple`} {
		if _, err := conn.Exec(t.Context(), sql); err != nil {
			t.Fatal(err)
		}
	}
	_ = conn.Close(t.Context())

	p.stopServices(t)
	b.compose(t, "stop", "postgres-backup", "openfga", "postgres")
	b.compose(t, "run", "--rm", "--no-deps", "-T", "postgres-backup", "restore", moment)
	b.compose(t, "up", "-d", "--no-deps", "postgres")
	b.compose(t, "exec", "-T", "postgres", "postgres-backup", "wait")
	b.compose(t, "up", "-d", "--wait", "openfga", "postgres-backup")
	var report recovery.Report
	if err := p.recovery(t, "check", &report); err != nil || len(report.Unchecked) != 1 { // the test has no table schema_migrations
		t.Errorf("recovery check = %+v, %v", report, err)
	}
	var rebuilt recovery.Rebuilt
	if err := p.recovery(t, "rebuild", &rebuilt); err != nil {
		t.Errorf("recovery rebuild = %+v, %v", rebuilt, err)
	}
	p.startAgain(t)
	sameView(t, p.seen(t), want)
}

// recoverFromLoss destroys the databases and the object store while somebody works.
func (b *backedUp) recoverFromLoss(t *testing.T) {
	p := b.p
	b.compose(t, "stop", "attachments-backup") // a loss between two copies
	late := p.attach(t, "KE-002", "not copied yet")
	want := p.seen(t)

	work := p.keepWorking()
	archived := query[int64](t, b.dsn, `SELECT archived_count FROM pg_stat_archiver`)
	for query[int64](t, b.dsn, `SELECT archived_count FROM pg_stat_archiver`) == archived {
		time.Sleep(100 * time.Millisecond)
	}
	time.Sleep(45 * time.Second) // nearly the worst moment: the next segment would be archived after a minute
	number := query[int64](t, p.env["ONTO_DB_DSN"], `SELECT last_value FROM edits.outbox_id_seq`)
	lost := time.Now()
	b.compose(t, "kill", "postgres", "openfga", "rustfs")
	done := work()
	b.compose(t, "rm", "-f", "-s", "postgres", "postgres-backup", "openfga", "openfga-migrate", "rustfs", "attachments-backup")
	run(t, "docker", "volume", "rm", b.project+"_pgdata", b.project+"_rustfs-data")
	p.stopServices(t)
	p.report(t, "WO-20261219-0001")

	began := time.Now()
	b.compose(t, "run", "--rm", "--no-deps", "-T", "postgres-backup", "restore")
	b.compose(t, "up", "-d", "--no-deps", "postgres", "rustfs")
	b.compose(t, "exec", "-T", "postgres", "postgres-backup", "wait")
	b.compose(t, "up", "-d", "--wait", "openfga")
	b.compose(t, "run", "--rm", "--no-deps", "-T", "attachments-backup",
		`rclone copy "backup:$ONTO_BACKUP_S3_BUCKET/attachments" "source:$ONTO_S3_BUCKET" --checksum --fast-list`)
	var report recovery.Report
	if err := p.recovery(t, "check", &report); err == nil || len(report.Problems) != 1 || report.Attachments.Bound != 2 || report.Attachments.Missing != 1 ||
		!strings.Contains(report.Attachments.Examples[0], late) {
		t.Errorf("recovery check = %+v, want only the late attachment to be missing; %v", report, err)
	}
	var rebuilt recovery.Rebuilt
	if err := p.recovery(t, "rebuild", &rebuilt); err != nil || rebuilt.Permissions != 0 {
		t.Errorf("recovery rebuild = %+v, %v", rebuilt, err)
	}
	p.startAgain(t)
	took := time.Since(began)

	// What was done until shortly before the loss is there without gaps, in the log and in the object.
	notes := strings.Fields(query[string](t, p.env["ONTO_DB_DSN"], `SELECT COALESCE(string_agg(parameters->>'dispositionNote', ' ' ORDER BY created_at), '')
FROM edits.action_run WHERE action_type = 'reviewReconciliationItem' AND status = 'COMMITTED' AND parameters->>'dispositionNote' LIKE 'note-%'`))
	for i, note := range notes {
		if note != noteOf(i) {
			t.Fatalf("the notes end with %v", notes[max(0, i-3):])
		}
	}
	if len(notes) == 0 || len(done) < len(notes) {
		t.Fatalf("%d notes of %d are left", len(notes), len(done))
	}
	expect(t, "item", p.object(t, "reviewer_chen", "enterprise_agent", "ReconciliationItem", "REC-P001"), map[string]any{"dispositionNote": notes[len(notes)-1]})
	loss := time.Duration(0)
	if len(done) > len(notes) {
		loss = lost.Sub(done[len(notes)])
	}
	t.Logf("%d of %d notes are left: the last %s were lost; the platform was back after %s", len(notes), len(done), loss.Round(time.Second), took.Round(time.Second))
	if loss > maxLoss {
		t.Errorf("%s were lost", loss)
	}
	if got := p.download(t, b.certificate); got != "the certificate of 2026" {
		t.Errorf("attachment = %q", got)
	}
	delete(want, "finance_zhang ReconciliationItem") // which has the notes
	sameView(t, p.seen(t), want)

	// Work goes on: the external systems are read, secrets can be decrypted to reach them, and there are backups again.
	p.sync(t)
	if res := p.apply(t, "alice", "mro", "assignWorkOrder", map[string]any{"workOrder": "WO-20261219-0001", "technician": "engineer_li", "note": "after the restore"}); res["status"] != "COMMITTED" {
		t.Errorf("assignWorkOrder = %v", res)
	}
	p.synchronized(t, map[string]any{"work_order_id": "WO-20261219-0001", "technician_id": "engineer_li"})
	if again := query[int64](t, p.env["ONTO_DB_DSN"], `SELECT count(*) FROM edits.outbox WHERE id <= $1 AND created_at > $2`, number, began); again > 0 {
		t.Errorf("%d changes have the numbers of earlier ones, which the external systems may know", again)
	}
	b.compose(t, "up", "-d", "--wait", "postgres-backup", "attachments-backup")
	b.compose(t, "exec", "-T", "postgres-backup", "postgres-backup", "run")
	b.waitForArchive(t)
	b.compose(t, "exec", "-T", "postgres-backup", "postgres-backup", "status")
}

func noteOf(i int) string { return fmt.Sprintf("note-%d", i) }

// keepWorking writes one note after the other until the platform does not answer. The result waits for that and
// returns when each note was confirmed.
func (p *platform) keepWorking() func() []time.Time {
	var done []time.Time
	var all sync.WaitGroup
	all.Go(func() {
		client := &http.Client{Timeout: 10 * time.Second}
		for {
			body := must(json.Marshal(map[string]any{"parameters": map[string]any{"item": "REC-P001", "decision": "CONFIRMED", "dispositionNote": noteOf(len(done))}}))
			req := must(http.NewRequest(http.MethodPost, p.url["action-service"]+applyPath("enterprise_agent", "reviewReconciliationItem"), bytes.NewReader(body)))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+p.token["reviewer_chen"])
			res, err := client.Do(req)
			if err != nil {
				return
			}
			res.Body.Close()
			if res.StatusCode/100 != 2 {
				return
			}
			done = append(done, time.Now())
			time.Sleep(200 * time.Millisecond)
		}
	})
	return func() []time.Time { all.Wait(); return done }
}
