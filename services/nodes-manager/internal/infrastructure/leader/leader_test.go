package leader

import (
	"context"
	"testing"
	"time"

	"go.uber.org/zap"
	"k8s.io/client-go/kubernetes/fake"
)

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatal("never happened: " + what)
}

func TestOneReplicaLeadsAndTheOtherTakesOver(t *testing.T) {
	kube := fake.NewClientset()
	cfg := func(id string) Config {
		return Config{Namespace: "ns", Name: "nodes-manager", Identity: id, LeaseDuration: 1200 * time.Millisecond}
	}
	ctxA, stopA := context.WithCancel(t.Context())
	a := Start(ctxA, kube, cfg("a"), zap.NewNop())
	eventually(t, "a leads", a.Leading)

	b := Start(t.Context(), kube, cfg("b"), zap.NewNop())
	time.Sleep(500 * time.Millisecond)
	if b.Leading() {
		t.Fatal("b leads while a does")
	}

	stopA()
	eventually(t, "a stops leading", func() bool { return !a.Leading() })
	eventually(t, "b takes over", b.Leading)
}

func TestAlwaysLeads(t *testing.T) {
	if !Always().Leading() {
		t.Fatal("a single replica must lead")
	}
}
