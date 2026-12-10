package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDrillOffsite_aFreshBucketIsNeverInitializedByADrill(t *testing.T) {
	srv, _ := drillServer(t)
	f := withFakeS3(t, srv)
	_, r := drillAs(t, srv, "offsite")
	if r.Status != drillNoBackup || r.Reason != "no_offsite_backup" {
		t.Fatalf("%+v", r)
	}
	if got := f.Keys(); len(got) != 0 {
		t.Fatalf("the drill wrote to the store: %v", got)
	}
	if _, err := os.Stat(filepath.Join(srv.cfg.DataDir, storeIDFile)); err == nil {
		t.Fatal("the drill remembered a store id")
	}
}

func TestDrillOffsite_aRememberedStoreWhoseMarkerIsGoneIsAFailureNotAMissingBackup(t *testing.T) {
	srv, _ := offsiteDrillServer(t)
	f := srv.fakeS3(t)
	if err := srv.offsiteTestStore(t).Delete(t.Context(), ".noteroot-store"); err != nil {
		t.Fatal(err)
	}
	_ = f
	_, r := drillAs(t, srv, "offsite")
	if r.Status != drillFail || r.Reason != "marker_missing" {
		t.Fatalf("%+v", r)
	}
}

func TestDrillOffsite_aDrillWaitsForAShipmentAndTimesOutRatherThanSeeingHalfABackup(t *testing.T) {
	srv, _ := offsiteDrillServer(t)
	srv.drills.timeout = 50 * time.Millisecond
	if err := srv.offsite.acquire(context.Background()); err != nil { // a shipment in progress
		t.Fatal(err)
	}
	_, r := drillAs(t, srv, "offsite")
	srv.offsite.release()
	if r.Status != drillFail || r.Reason != "timeout" {
		t.Fatalf("%+v", r)
	}
	srv.drills.timeout = defaultDrillTimeout
	if _, r := drillAs(t, srv, "offsite"); r.Status != drillPass {
		t.Fatalf("after the shipment: %+v", r)
	}
}

func TestDrillOffsite_aCallerThatWentAwayDoesNotOverwriteTheLastResult(t *testing.T) {
	srv, _ := offsiteDrillServer(t)
	if _, r := drillAs(t, srv, "local"); r.Status != drillPass {
		t.Fatalf("%+v", r)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequest(http.MethodPost, "/n/work/backup/drill?source=offsite", nil).WithContext(ctx)
	srv.http.Handler.ServeHTTP(httptest.NewRecorder(), req)
	if got := srv.drills.get("work"); got.Status != drillPass || got.Source != "local" {
		t.Fatalf("a cancelled request replaced the last result: %+v", got)
	}
}

func TestDrillOffsite_theBearerRouteNeedsBackupWrite(t *testing.T) {
	srv, _ := offsiteDrillServer(t)
	ro := issueToken(t, srv, `{"name":"ro","scopes":"backup:read"}`)
	rw := issueToken(t, srv, `{"name":"rw","scopes":"backup:write"}`)
	target := "/api/v1/n/work/backup/drill?source=offsite"
	if rec := doReq(t, srv, http.MethodPost, target, "", map[string]string{"Authorization": "Bearer " + ro.Token}); rec.Code != http.StatusForbidden {
		t.Fatalf("read scope: %d", rec.Code)
	}
	rec := doReq(t, srv, http.MethodPost, target, "", map[string]string{"Authorization": "Bearer " + rw.Token})
	var r DrillResult
	_ = json.Unmarshal(rec.Body.Bytes(), &r)
	if rec.Code != http.StatusOK || r.Status != drillPass || r.Source != "offsite" {
		t.Fatalf("write scope: %d %+v", rec.Code, r)
	}
}

func TestDrillOffsite_aShipmentWaitsForARunningDrill(t *testing.T) {
	srv, _ := drillServer(t)
	f := withFakeS3(t, srv)
	if err := srv.offsite.acquire(context.Background()); err != nil { // a drill in progress
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		srv.runBackupSweep()
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("the shipment did not wait for the drill")
	case <-time.After(150 * time.Millisecond):
	}
	if len(remoteKeys(f)) != 0 {
		t.Fatalf("objects were written during the drill: %v", remoteKeys(f))
	}
	srv.offsite.release()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the shipment never went on")
	}
	if getOffsite(t, srv).Status != offsiteOK {
		t.Fatalf("%+v", getOffsite(t, srv))
	}
}
