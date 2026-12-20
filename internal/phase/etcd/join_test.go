package etcd

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/onmk613/kphase/internal/bom"
	"github.com/onmk613/kphase/internal/constants"
	etcdapi "github.com/onmk613/kphase/internal/etcd"
	"github.com/onmk613/kphase/internal/phase"
)

func TestJoinAddsLearnerWaitsForCatchUpAndPromotes(t *testing.T) {
	cluster, hosts := testCluster(false, "m1", "m2")
	clock := newTestClock()
	paths := constants.Paths{Root: t.TempDir()}

	var members []etcdapi.Member
	members = append(members, memberHealthy(1, "m1"))
	api := &fakeAPI{}
	api.membersFn = func(context.Context) ([]etcdapi.Member, error) {
		return append([]etcdapi.Member(nil), members...), nil
	}
	api.addFn = func(_ context.Context, _ string, peerURLs []string) (uint64, error) {
		if len(peerURLs) != 1 || peerURLs[0] != "https://10.0.0.2:2380" {
			t.Errorf("AddLearner peerURLs = %v", peerURLs)
		}
		members = append(members, etcdapi.Member{ID: 2, PeerURLs: peerURLs, IsLearner: true})
		return 2, nil
	}
	api.promoteFn = func(context.Context, uint64) error {
		for i := range members {
			if members[i].ID == 2 {
				members[i].IsLearner = false
				members[i].Name = "m2"
			}
		}
		return nil
	}
	localRaft := uint64(0)
	api.statusFn = func(_ context.Context, ep string) (etcdapi.Status, error) {
		if strings.Contains(ep, "10.0.0.1") {
			return etcdapi.Status{Endpoint: ep, Healthy: true, MemberID: 1, Leader: 1, RaftIndex: 100}, nil
		}
		localRaft += 40 // 每轮追 40，第三轮追平 / catch up 40 per round; caught up on the third round
		return etcdapi.Status{Endpoint: ep, Healthy: true, MemberID: 2, Leader: 1, RaftIndex: localRaft, IsLearner: true}, nil
	}

	local := newFakeLocal()
	svc := &fakeServices{}
	pc, _ := newPhaseContext(t, cluster, &hosts[1], clock)
	pc.Paths = paths
	p := testPhase(modeJoin, api, local, svc, clock)

	if err := p.Run(context.Background(), pc); err != nil {
		t.Fatalf("Run: %v", err)
	}
	// 清单必须被改写为 existing + 真实成员列表（learners 也算成员）。
	data, err := os.ReadFile(paths.Resolve("/etc/systemd/system/" + etcdapi.ServiceName))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "--initial-cluster-state=existing") {
		t.Fatalf("清单 state 未改写：%s", data)
	}
	if !strings.Contains(string(data), "--initial-cluster=m1=https://10.0.0.1:2380,m2=https://10.0.0.2:2380") {
		t.Fatalf("清单 initial-cluster 未改写为实际成员：%s", data)
	}
	calls := api.Calls()
	if !containsCall(calls, "AddLearner:m2") || !containsCall(calls, "Promote:2") {
		t.Fatalf("调用序列缺少 add/promote：%v", calls)
	}
	if indexOf(calls, "AddLearner:m2") > indexOf(calls, "Promote:2") {
		t.Fatalf("promote 必须在 add 之后：%v", calls)
	}
	if indexOf(calls, "AddLearner:m2") > indexOfPrefix(calls, "Status:") {
		t.Fatalf("应先 AddLearner 再启动本机等健康：%v", calls)
	}
	// join 完成后本机有了数据目录；成员已是投票成员且健康时 Check 为真，
	// 重复 Run 不 add/promote。
	if err := local.PrepareDir(constants.EtcdDataDir+"/member/snap/db", 0o600); err != nil {
		t.Fatal(err)
	}
	done, err := p.Check(context.Background(), pc)
	if err != nil {
		t.Fatal(err)
	}
	if !done {
		t.Fatal("join 完成后 Check 必须为 true")
	}
	before := len(api.Calls())
	if err := p.Run(context.Background(), pc); err != nil {
		t.Fatalf("重复 Run（幂等）：%v", err)
	}
	for _, call := range api.Calls()[before:] {
		if strings.HasPrefix(call, "AddLearner") || strings.HasPrefix(call, "Promote") {
			t.Fatalf("已经是投票成员时不应再变更成员：%v", api.Calls()[before:])
		}
	}
}

func TestJoinSkipsAddWhenMemberAlreadyVoting(t *testing.T) {
	cluster, hosts := testCluster(false, "m1", "m2")
	clock := newTestClock()
	paths := constants.Paths{Root: t.TempDir()}
	api := &fakeAPI{}
	api.membersFn = func(context.Context) ([]etcdapi.Member, error) {
		return []etcdapi.Member{memberHealthy(1, "m1"), memberHealthy(2, "m2")}, nil
	}
	api.statusFn = func(_ context.Context, ep string) (etcdapi.Status, error) {
		return etcdapi.Status{Endpoint: ep, Healthy: true, MemberID: 2, RaftIndex: 100}, nil
	}
	pc, _ := newPhaseContext(t, cluster, &hosts[1], clock)
	pc.Paths = paths
	// 已是投票成员的节点一定有数据目录（否则应被拒绝，见下一个测试）。
	p := testPhase(modeJoin, api, newFakeLocal(constants.EtcdDataDir+"/member/snap/db"), &fakeServices{}, clock)
	if err := p.Run(context.Background(), pc); err != nil {
		t.Fatalf("Run: %v", err)
	}
	for _, call := range api.Calls() {
		if strings.HasPrefix(call, "AddLearner") || strings.HasPrefix(call, "Promote") {
			t.Fatalf("已是投票成员时不应做成员变更：%v", api.Calls())
		}
	}
}

func TestJoinCatchUpTimeoutIsBounded(t *testing.T) {
	cluster, hosts := testCluster(false, "m1", "m2")
	clock := newTestClock()
	paths := constants.Paths{Root: t.TempDir()}
	members := []etcdapi.Member{memberHealthy(1, "m1"), {ID: 2, PeerURLs: []string{"https://10.0.0.2:2380"}, IsLearner: true}}
	api := &fakeAPI{}
	api.membersFn = func(context.Context) ([]etcdapi.Member, error) {
		return append([]etcdapi.Member(nil), members...), nil
	}
	api.statusFn = func(_ context.Context, ep string) (etcdapi.Status, error) {
		if strings.Contains(ep, "10.0.0.1") {
			return etcdapi.Status{Endpoint: ep, Healthy: true, MemberID: 1, Leader: 1, RaftIndex: 1000}, nil
		}
		// 本机永远追不上：promote 也应一直被拒绝。
		return etcdapi.Status{Endpoint: ep, Healthy: true, MemberID: 2, Leader: 1, RaftIndex: 1, IsLearner: true}, nil
	}
	api.promoteFn = func(context.Context, uint64) error {
		return fmt.Errorf("etcdserver: learner not ready")
	}
	pc, _ := newPhaseContext(t, cluster, &hosts[1], clock)
	pc.Paths = paths
	p := testPhase(modeJoin, api, newFakeLocal(), &fakeServices{}, clock)
	p.Timeout = 4
	p.Interval = 1

	err := p.Run(context.Background(), pc)
	if err == nil {
		t.Fatal("追平超时必须返回错误")
	}
	if !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("err = %v", err)
	}
	statusCalls := 0
	for _, call := range api.Calls() {
		if strings.HasPrefix(call, "Status:") {
			statusCalls++
		}
	}
	if statusCalls > 20 {
		t.Fatalf("轮询必须有界，status 调用 %d 次", statusCalls)
	}
}

func TestJoinRefusesWhenNodeNotInConfiguration(t *testing.T) {
	cluster, hosts := testCluster(false, "m1", "m2")
	clock := newTestClock()
	// 构造一个“本机运行 etcd 但不在配置的成员表里”的场景（角色刚被改掉）。
	stub := &stubProvider{
		form:       etcdapi.FormStacked,
		local:      etcdapi.Local{Name: "m9", Member: true, PeerURLs: []string{"https://10.0.0.9:2380"}, ClientURL: "https://10.0.0.9:2379", DataDir: constants.EtcdDataDir, ServiceName: etcdapi.ServiceName},
		names:      []string{"m1", "m2"},
		configured: []string{"m1=https://10.0.0.1:2380", "m2=https://10.0.0.2:2380"},
	}
	pc, _ := newPhaseContext(t, cluster, &hosts[0], clock)
	p := testPhase(modeJoin, &fakeAPI{}, newFakeLocal(), &fakeServices{}, clock)
	p.ProviderFactory = func(*phase.Context) (etcdapi.Provider, error) { return stub, nil }
	err := p.Run(context.Background(), pc)
	if err == nil || !strings.Contains(err.Error(), "not among the etcd members") {
		t.Fatalf("err = %v, want 拒绝非配置成员", err)
	}
}

// TestJoinFailureRollsBackLearner：AddLearner 之后失败，必须停本机 etcd、
// 删除数据目录、再移除 learner；只移除成员会让下一次 join 以旧数据目录启动。
func TestJoinFailureRollsBackLearner(t *testing.T) {
	cluster, hosts := testCluster(false, "m1", "m2")
	clock := newTestClock()
	paths := constants.Paths{Root: t.TempDir()}
	members := []etcdapi.Member{memberHealthy(1, "m1")}
	api := &fakeAPI{}
	api.membersFn = func(context.Context) ([]etcdapi.Member, error) {
		return append([]etcdapi.Member(nil), members...), nil
	}
	api.addFn = func(_ context.Context, _ string, peerURLs []string) (uint64, error) {
		members = append(members, etcdapi.Member{ID: 2, PeerURLs: peerURLs, IsLearner: true})
		return 2, nil
	}
	api.removeFn = func(_ context.Context, _ uint64) error {
		members = members[:len(members)-1]
		return nil
	}
	// 本机 etcd 永远不健康 → 等待超时 → 触发回滚。
	api.statusFn = func(_ context.Context, ep string) (etcdapi.Status, error) {
		if strings.Contains(ep, "10.0.0.1") {
			return etcdapi.Status{Endpoint: ep, Healthy: true, MemberID: 1, Leader: 1, RaftIndex: 100}, nil
		}
		return etcdapi.Status{Endpoint: ep, Healthy: false, MemberID: 2, Errors: []string{"未追平"}}, nil
	}
	local := newFakeLocal(constants.EtcdDataDir + "/member/snap/db")
	svc := &fakeServices{active: true}
	pc, _ := newPhaseContext(t, cluster, &hosts[1], clock)
	pc.Paths = paths
	p := testPhase(modeJoin, api, local, svc, clock)
	p.Timeout = 2
	p.Interval = 1

	err := p.Run(context.Background(), pc)
	if err == nil {
		t.Fatal("本机 etcd 不健康时 join 必须失败")
	}
	// 回滚顺序：stop → 删除数据目录 → RemoveMember。
	if got := strings.Join(svc.recorded(), ","); !strings.Contains(got, "stop:"+etcdapi.ServiceName) {
		t.Fatalf("失败后必须停止本机 etcd，实际动作 %q", got)
	}
	if _, removed := local.snapshot(); len(removed) != 1 || removed[0] != constants.EtcdDataDir {
		t.Fatalf("失败后必须删除数据目录 %s，实际 %v", constants.EtcdDataDir, removed)
	}
	if local.Exists(constants.EtcdDataDir + "/member/snap/db") {
		t.Fatal("数据目录下的文件必须一并删除")
	}
	calls := api.Calls()
	if !containsCall(calls, "RemoveMember:2") {
		t.Fatalf("失败后必须移除 learner：%v", calls)
	}
	if indexOf(calls, "RemoveMember:2") < indexOfPrefix(calls, "Status:") {
		t.Fatalf("RemoveMember 必须在等待失败之后：%v", calls)
	}
	if len(members) != 1 {
		t.Fatalf("learner 应已从成员表移除：%v", members)
	}
	// 待重启标记保留：下一次 Check 仍为未完成。
	if done, err := p.Check(context.Background(), pc); err != nil || done {
		t.Fatalf("回滚后 Check 应为未完成（done=%v err=%v）", done, err)
	}
}

// TestJoinRefusesWhenDataDirMissingButMemberVoting：投票成员还在集群里、本机数据目录
// 却没了（重装/误删），必须明确要求先 etcdctl member remove，而不是原地“续跑”。
func TestJoinRefusesWhenDataDirMissingButMemberVoting(t *testing.T) {
	cluster, hosts := testCluster(false, "m1", "m2")
	clock := newTestClock()
	paths := constants.Paths{Root: t.TempDir()}
	api := &fakeAPI{}
	api.membersFn = func(context.Context) ([]etcdapi.Member, error) {
		return []etcdapi.Member{memberHealthy(1, "m1"), memberHealthy(2, "m2")}, nil
	}
	pc, _ := newPhaseContext(t, cluster, &hosts[1], clock)
	pc.Paths = paths
	p := testPhase(modeJoin, api, newFakeLocal(), &fakeServices{}, clock)

	err := p.Run(context.Background(), pc)
	if err == nil || !strings.Contains(err.Error(), "etcdctl member remove 2") || !strings.Contains(err.Error(), "data directory") {
		t.Fatalf("err = %v，要求提示先移除同名投票成员", err)
	}
	for _, call := range api.Calls() {
		if strings.HasPrefix(call, "AddLearner") || strings.HasPrefix(call, "RemoveMember") || strings.HasPrefix(call, "Status") {
			t.Fatalf("拒绝时不应做任何成员变更或启动：%v", api.Calls())
		}
	}
}

// stubProvider 用于构造真实 Provider 不会出现的边界场景。
type stubProvider struct {
	form       etcdapi.Form
	local      etcdapi.Local
	names      []string
	configured []string
	// memberEndpoints / clientEndpoints 让测试区分 init 与 join 的端点视角。
	memberEndpoints []string
	clientEndpoints []string
}

func (s *stubProvider) Form() etcdapi.Form        { return s.form }
func (s *stubProvider) Local() etcdapi.Local      { return s.local }
func (s *stubProvider) ConfiguredNames() []string { return s.names }
func (s *stubProvider) MemberConfig() (etcdapi.Config, error) {
	endpoints := s.memberEndpoints
	if len(endpoints) == 0 {
		endpoints = []string{"https://10.0.0.1:2379"}
	}
	return etcdapi.Config{Endpoints: endpoints}, nil
}
func (s *stubProvider) ClientConfig() (etcdapi.Config, error) {
	endpoints := s.clientEndpoints
	if len(endpoints) == 0 {
		return s.MemberConfig()
	}
	return etcdapi.Config{Endpoints: endpoints}, nil
}

func containsCall(calls []string, want string) bool {
	return indexOf(calls, want) >= 0
}

func indexOf(calls []string, want string) int {
	for i, c := range calls {
		if c == want {
			return i
		}
	}
	return -1
}

func indexOfPrefix(calls []string, prefix string) int {
	for i, c := range calls {
		if strings.HasPrefix(c, prefix) {
			return i
		}
	}
	return -1
}

func TestJoinAfterBootstrapKeepsRenderedFile(t *testing.T) {
	cluster, hosts := testCluster(false, "m1", "m2")
	clock := newTestClock()
	paths := constants.Paths{Root: t.TempDir()}
	// 数据目录已经初始化：join 不能再改写 --initial-cluster*。
	api := &fakeAPI{}
	api.membersFn = func(context.Context) ([]etcdapi.Member, error) {
		return []etcdapi.Member{memberHealthy(1, "m1"), memberHealthy(2, "m2")}, nil
	}
	api.statusFn = func(_ context.Context, ep string) (etcdapi.Status, error) {
		return etcdapi.Status{Endpoint: ep, Healthy: true, MemberID: 2, RaftIndex: 50}, nil
	}
	local := newFakeLocal(constants.EtcdDataDir + "/member/snap/db")
	pc, _ := newPhaseContext(t, cluster, &hosts[1], clock)
	pc.Paths = paths
	before := desiredUnit(t, pc)
	if err := os.MkdirAll(paths.Resolve("/etc/systemd/system"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.Resolve("/etc/systemd/system/"+etcdapi.ServiceName), before, 0o644); err != nil {
		t.Fatal(err)
	}
	p := testPhase(modeJoin, api, local, &fakeServices{}, clock)
	if err := p.Run(context.Background(), pc); err != nil {
		t.Fatalf("Run: %v", err)
	}
	data, err := os.ReadFile(paths.Resolve("/etc/systemd/system/" + etcdapi.ServiceName))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != string(before) {
		t.Fatalf("数据目录已初始化时不应改写清单（会与 control-plane phase 争抢）：\n%s", data)
	}
	for _, call := range api.Calls() {
		if strings.HasPrefix(call, "AddLearner") || strings.HasPrefix(call, "Promote") {
			t.Fatalf("已是投票成员时不应做成员变更：%v", api.Calls())
		}
	}
	// Check 也应为完成（成员存在 + 健康 + 已 promote）。
	done, err := p.Check(context.Background(), pc)
	if err != nil || !done {
		t.Fatalf("done = %v, err = %v", done, err)
	}
}

// TestExpectedArtifactRendersStructuredJoinFlags 覆盖生产路径：join 首启不是
// “渲染后正则改写”，而是把真实成员列表与 existing 状态作为结构化 flags 渲染。
func TestExpectedArtifactRendersStructuredJoinFlags(t *testing.T) {
	cluster, hosts := testCluster(false, "m1", "m2")
	clock := newTestClock()
	pc, _ := newPhaseContext(t, cluster, &hosts[1], clock)
	pc.BOM = bom.MustLoad()
	api := &fakeAPI{}
	api.membersFn = func(context.Context) ([]etcdapi.Member, error) {
		return []etcdapi.Member{memberHealthy(1, "m1"), memberHealthy(2, "m2")}, nil
	}
	local := newFakeLocal()
	p := testPhase(modeJoin, api, local, &fakeServices{}, clock)
	prov, err := p.provider(pc)
	if err != nil {
		t.Fatalf("provider: %v", err)
	}
	_, content, err := p.expectedArtifact(context.Background(), pc, prov, api)
	if err != nil {
		t.Fatalf("expectedArtifact: %v", err)
	}
	s := string(content)
	for _, want := range []string{
		"--initial-cluster=m1=https://10.0.0.1:2380,m2=https://10.0.0.2:2380",
		"--initial-cluster-state=existing",
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("expectedArtifact 缺少 %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, "--initial-cluster-state=new") {
		t.Fatalf("join 首启不能再用 new:\n%s", s)
	}
}
