package markcontrolplane

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"

	"github.com/onmk613/kphase/internal/phase"
)

// TestWaitRegisteredTimesOut：Node 一直没注册时等待有界（假时钟推进），错误里
// 带节点名与排障提示；权限错误则立刻失败，不等到超时。
func TestWaitRegisteredTimesOut(t *testing.T) {
	p, pc, _ := testPhase(t)
	// 集群里还没有 Node 对象：kubelet 尚未注册。
	client := fake.NewSimpleClientset()
	clock := time.Unix(1700000000, 0)
	now := func() time.Time { return clock }
	sleeps := 0
	p.WaitKnobs = phase.WaitKnobs{
		Timeout: 6 * time.Second, Interval: 2 * time.Second, Clock: now,
		Sleep: func(d time.Duration) { sleeps++; clock = clock.Add(d) },
	}
	_, err := p.waitRegistered(context.Background(), pc, client)
	if err == nil || !strings.Contains(err.Error(), "m1") || !strings.Contains(err.Error(), "timed out") || !strings.Contains(err.Error(), "kubectl get csr") {
		t.Fatalf("err = %v，期望有界的注册超时与排障提示", err)
	}
	if sleeps == 0 || sleeps > 5 {
		t.Fatalf("轮询次数应在 1~5 之间（有界等待），实际 sleep %d 次", sleeps)
	}

	// Forbidden 不会自己好转：立刻失败。
	forbidden := fake.NewSimpleClientset()
	forbidden.PrependReactor("get", "nodes", func(ktesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(corev1.Resource("nodes"), "m1", errors.New("denied"))
	})
	pcForbidden := *pc
	pcForbidden.Client = forbidden
	sleeps = 0
	p.WaitKnobs = phase.WaitKnobs{Timeout: time.Hour, Interval: time.Second, Clock: now, Sleep: func(time.Duration) { sleeps++ }}
	_, err = p.waitRegistered(context.Background(), &pcForbidden, forbidden)
	if err == nil || !strings.Contains(err.Error(), "denied") {
		t.Fatalf("权限错误应立刻失败并说明原因：%v", err)
	}
	if sleeps != 0 {
		t.Fatalf("权限错误不应重试，实际 sleep %d 次", sleeps)
	}
}
