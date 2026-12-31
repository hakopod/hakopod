package api

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hakopod/hakopod/internal/advisory"
	"github.com/hakopod/hakopod/internal/cluster"
	"github.com/hakopod/hakopod/internal/spec"
	"github.com/hakopod/hakopod/internal/store"
)

type notificationProject struct {
	name   string
	app    store.Application
	target store.NotificationTarget
}

func notificationProjects(t *testing.T, names ...string) (*Server, store.Principal, map[string]notificationProject) {
	t.Helper()
	db := notificationTestDB(t)
	ctx := context.Background()
	token, err := db.Bootstrap(ctx, "notification-shares")
	if err != nil {
		t.Fatal(err)
	}
	p, err := db.Authenticate(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{Store: db, Auth: AuthConfig{DeploymentMode: cluster.DeploymentSelfHosted, EncryptionKey: base64.StdEncoding.EncodeToString([]byte(strings.Repeat("k", 32)))}}
	projects := map[string]notificationProject{}
	for _, name := range names {
		if _, err = db.Pool.Exec(ctx, "INSERT INTO projects(name) VALUES($1)", name); err != nil {
			t.Fatal(err)
		}
		if _, err = db.Pool.Exec(ctx, "INSERT INTO environments(project,name) VALUES($1,'development')", name); err != nil {
			t.Fatal(err)
		}
		parsed, err := spec.Parse([]byte("name='app'\n[services.api]\nimage='nginx:alpine'"))
		if err != nil {
			t.Fatal(err)
		}
		d, err := db.Accept(ctx, p, name, "development", parsed, 0, "initial-"+name)
		if err != nil {
			t.Fatal(err)
		}
		app, err := db.Application(ctx, d.ApplicationID)
		if err != nil {
			t.Fatal(err)
		}
		id := store.NewID()
		encrypted, err := s.encryptAuth(store.JSON(notificationSecret{Purpose: "deployment-notification", ApplicationID: app.ID, TargetID: id, Destination: "https://" + name + ".example.com/hook", SigningSecret: strings.Repeat("s", 32)}))
		if err != nil {
			t.Fatal(err)
		}
		target, err := db.PutNotificationTarget(ctx, p, app, store.NotificationTarget{ID: id, ApplicationID: app.ID, Name: name, Kind: "webhook", Enabled: true, Events: []string{"succeeded", "failed"}, Destination: encrypted}, 0)
		if err != nil {
			t.Fatal(err)
		}
		projects[name] = notificationProject{name, app, target}
	}
	return s, p, projects
}

func queueNotifications(t *testing.T, db *store.Store, p notificationProject, n int, age time.Duration) {
	t.Helper()
	if _, err := db.Pool.Exec(context.Background(), `INSERT INTO deployment_notification_deliveries(id,target_id,target_revision,payload,created_at)
 SELECT $1||'-'||n,$2,$3,jsonb_build_object('status','succeeded'),now()-$4::interval FROM generate_series(1,$5) n`, p.name, p.target.ID, p.target.Revision, age, n); err != nil {
		t.Fatal(err)
	}
}

// Four projects have receivers that never answer and older messages. The fifth
// project's message must not wait for them, and the work stays bounded.
func TestSlowNotificationReceiversDoNotDelayOtherProjects(t *testing.T) {
	slow := []string{"slow-a", "slow-b", "slow-c", "slow-d"}
	s, _, projects := notificationProjects(t, append(slow, "quick")...)
	for _, name := range slow {
		queueNotifications(t, s.Store, projects[name], 20, time.Hour)
	}
	queueNotifications(t, s.Store, projects["quick"], 3, time.Minute)
	var mu sync.Mutex
	running, most, mostOfOne := map[string]int{}, 0, 0
	quick := make(chan struct{}, 3)
	fake := &http.Client{Transport: notificationRoundTrip(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		running[r.URL.Host]++
		total := 0
		for _, n := range running {
			total, mostOfOne = total+n, max(mostOfOne, n)
		}
		most = max(most, total)
		mu.Unlock()
		defer func() { mu.Lock(); running[r.URL.Host]--; mu.Unlock() }()
		if r.URL.Host == "quick.example.com" {
			quick <- struct{}{}
			return &http.Response{StatusCode: 204, Body: io.NopCloser(strings.NewReader(""))}, nil
		}
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second): // a real receiver can take 15 seconds
		}
		return nil, errors.New("no answer")
	})}
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		sender := newNotificationSender()
		defer sender.running.Wait()
		for ctx.Err() == nil {
			s.deliverNotifications(ctx, fake, sender)
			time.Sleep(100 * time.Millisecond)
		}
	}()
	defer func() { stop(); <-done }()
	start := time.Now()
	for i := range 3 {
		select {
		case <-quick:
		case <-time.After(6*time.Second - time.Since(start)):
			t.Fatalf("the quick project got %d of 3 messages in six seconds", i)
		}
	}
	t.Logf("three messages after %v", time.Since(start))
	mu.Lock()
	defer mu.Unlock()
	if most > 6 || mostOfOne > 2 {
		t.Fatalf("%d messages at once, %d of one project", most, mostOfOne)
	}
}

// One project cannot take all the room in the queue. This one already holds more
// than its share: it keeps what it has and gets nothing new.
func TestOneProjectCannotFillTheNotificationQueue(t *testing.T) {
	s, p, projects := notificationProjects(t, "flood", "other")
	ctx := context.Background()
	queueNotifications(t, s.Store, projects["flood"], 5000, time.Minute)
	finish := func(name string) (queued, skipped int) {
		t.Helper()
		project := projects[name]
		for i := range 2 {
			next, err := s.Store.Accept(ctx, p, name, "development", project.app.Spec, int64(i+1), fmt.Sprintf("%s-release-%d", name, i))
			if err != nil {
				t.Fatal(err)
			}
			if _, err = s.Store.Pool.Exec(ctx, "UPDATE deployments SET status='failed' WHERE id=$1", next.ID); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.Store.Pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM deployment_notification_deliveries WHERE target_id=$1 AND payload->>'status'='failed'),
 (SELECT count(*) FROM deployment_events e JOIN deployments d ON d.id=e.deployment_id WHERE d.application_id=$2 AND e.type='notification_skipped')`, project.target.ID, project.app.ID).Scan(&queued, &skipped); err != nil {
			t.Fatal(err)
		}
		return queued, skipped
	}
	if queued, skipped := finish("flood"); queued != 0 || skipped != 2 {
		t.Errorf("the project above its share queued %d and reported %d", queued, skipped)
	}
	if queued, skipped := finish("other"); queued != 2 || skipped != 0 {
		t.Errorf("the other project queued %d of 2 messages and %d were dropped", queued, skipped)
	}
	if _, err := s.Store.TestNotification(ctx, p, projects["flood"].app, projects["flood"].target.ID, projects["flood"].target.Revision); err == nil {
		t.Error("the project above its share queued a test")
	}
	if _, err := s.Store.TestNotification(ctx, p, projects["other"].app, projects["other"].target.ID, projects["other"].target.Revision); err != nil {
		t.Errorf("the other project could not queue a test: %v", err)
	}
}

// Alarms and notifications must leave room for sign-in and account mail.
func TestBackgroundMailLeavesRoomForAccountMail(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	var connections atomic.Int32
	accepted := make(chan struct{}, 8)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			defer conn.Close()
			connections.Add(1)
			accepted <- struct{}{}
		}
	}()
	s := &Server{Auth: AuthConfig{SMTPAddress: listener.Addr().String(), SMTPFrom: "test@example.test", SMTPAllowDelivery: true}}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var sending sync.WaitGroup
	for range 4 {
		sending.Go(func() { _ = s.sendBackgroundMail(ctx, "someone@example.test", "fixture", "body") })
	}
	for range 2 {
		<-accepted
	}
	time.Sleep(50 * time.Millisecond)
	if n := connections.Load(); n != 2 {
		t.Errorf("%d background messages at once", n)
	}
	result := make(chan error, 1)
	go func() { result <- s.sendAuthMail(ctx, "admin@example.test", "fixture", "body") }()
	select {
	case <-accepted:
	case err := <-result:
		t.Errorf("account mail was refused: %v", err)
	}
	cancel()
	sending.Wait()
}

// The sender alone cannot prove the bound of one project: it also takes turns
// and has its own limit, and every server process has a sender.
func TestClaimsAreLimitedPerProject(t *testing.T) {
	s, _, projects := notificationProjects(t, "first", "second")
	ctx := context.Background()
	queueNotifications(t, s.Store, projects["first"], 5, time.Hour)
	claim := func() *store.NotificationDelivery {
		t.Helper()
		d, err := s.Store.ClaimNotification(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	first := claim()
	if first == nil || claim() == nil {
		t.Fatal("two messages of a project are not sent at once")
	}
	if third := claim(); third != nil {
		t.Fatalf("a third message of the project was claimed: %s", third.ID)
	}
	queueNotifications(t, s.Store, projects["second"], 1, time.Minute)
	if d := claim(); d == nil || d.Project != "second" {
		t.Fatalf("the other project got no turn: %+v", d)
	}
	if err := s.Store.FinishNotification(ctx, *first, "sent", ""); err != nil {
		t.Fatal(err)
	}
	if d := claim(); d == nil || d.Project != "first" {
		t.Fatalf("a finished message made no room: %+v", d)
	}
}

// Several projects at their share together fill what deployments may use. A
// security notification of another project must still be queued.
func TestFullQueueLeavesRoomForSecurityNotifications(t *testing.T) {
	names := []string{"flood-a", "flood-b", "flood-c", "flood-d", "quiet"}
	s, p, projects := notificationProjects(t, names...)
	ctx := context.Background()
	for _, name := range names {
		if _, err := s.Store.Pool.Exec(ctx, "UPDATE deployment_notification_targets SET events=events||'{security_advisory}' WHERE id=$1", projects[name].target.ID); err != nil {
			t.Fatal(err)
		}
	}
	queued := func(where string) (n int) {
		t.Helper()
		if err := s.Store.Pool.QueryRow(ctx, "SELECT count(*) FROM deployment_notification_deliveries WHERE "+where).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	// Fill the queue the way deployments do, as far as it lets them.
	for _, name := range names[:4] {
		var room int
		if err := s.Store.Pool.QueryRow(ctx, "SELECT deployment_notification_room($1,false)", name).Scan(&room); err != nil {
			t.Fatal(err)
		}
		queueNotifications(t, s.Store, projects[name], max(room, 0), time.Minute)
	}
	if n := queued("true"); n < 8000 || n >= 10000 {
		t.Fatalf("deployments can queue %d messages", n)
	}
	if _, err := s.Store.TestNotification(ctx, p, projects["quiet"].app, projects["quiet"].target.ID, projects["quiet"].target.Revision); err == nil {
		t.Error("a test message used the room for security notifications")
	}
	// Also for a project whose own deployments use its whole share.
	for _, name := range []string{"quiet", "flood-a"} {
		app := projects[name].app
		ok, err := s.Store.QueueSecurityNotification(ctx, store.SecurityCandidate{ApplicationID: app.ID, Name: app.Name, Project: app.Project, Environment: app.Environment}, advisory.Finding{AdvisoryID: "TEST-1", AdvisoryRevision: 1, Service: "api"}, "")
		if err != nil || !ok {
			t.Errorf("%s: the security notification waits: %t %v", name, ok, err)
		}
	}
	// The whole queue stays bounded.
	if n := queued("status IN ('pending','sending')"); n > 10000 {
		t.Fatalf("%d messages are waiting", n)
	}
}
