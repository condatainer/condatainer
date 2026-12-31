package scheduler

import (
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/settings/settingstest"
)

func TestDefaultSpecAndTimeout(t *testing.T) {
	settingstest.Override(t, "scheduler.ncpu", "4")
	settingstest.Override(t, "scheduler.mem", "8g")
	settingstest.Override(t, "scheduler.time", "01:30:00")
	settingstest.Override(t, "scheduler.timeout", "5")
	spec := model.DefaultSpec()
	if spec.CpusPerRank != 4 || spec.MemPerNodeMB != 8192 || spec.Time != 90*time.Minute {
		t.Errorf("spec = %+v", spec)
	}
	if CommandTimeout() != 5*time.Second {
		t.Errorf("timeout = %v", CommandTimeout())
	}
}

func TestProxyPerJobNamesTheJobKinds(t *testing.T) {
	for _, kind := range []string{ProxyCreate, ProxyHelper, ProxyRun} {
		if ProxyPerJob(kind) {
			t.Errorf("%s gets a proxy by default", kind)
		}
	}
	settingstest.OverrideList(t, "scheduler.proxy_per_job", ProxyCreate, ProxyRun)
	if !ProxyPerJob(ProxyCreate) || !ProxyPerJob(ProxyRun) || ProxyPerJob(ProxyHelper) {
		t.Error("only the named kinds get a proxy")
	}
	settingstest.OverrideList(t, "scheduler.proxy_per_job", ProxyAll)
	if !ProxyPerJob(ProxyCreate) || !ProxyPerJob(ProxyHelper) || !ProxyPerJob(ProxyRun) {
		t.Error("all names every kind")
	}
}
