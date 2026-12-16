package utils

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"testing"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
	gitssh "github.com/go-git/go-git/v5/plumbing/transport/ssh"
	gossh "golang.org/x/crypto/ssh"
)

func TestEnsureGitRepo(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "script", "demo")

	repo, err := EnsureGitRepo(dir)
	if err != nil {
		t.Fatalf("EnsureGitRepo create: %v", err)
	}
	if repo == nil {
		t.Fatal("EnsureGitRepo returned nil repository")
	}
	if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
		t.Fatalf("expected .git directory: %v", err)
	}
	head, err := repo.Reference(plumbing.HEAD, false)
	if err != nil {
		t.Fatalf("read HEAD: %v", err)
	}
	if want := plumbing.NewBranchReferenceName("main"); head.Target() != want {
		t.Fatalf("default branch = %s, want %s", head.Target(), want)
	}
	// 全新仓库尚未产生提交，HEAD 处于未出生状态。
	if _, err := repo.Head(); !errors.Is(err, plumbing.ErrReferenceNotFound) {
		t.Fatalf("fresh repo Head() err = %v, want ErrReferenceNotFound", err)
	}

	// 二次调用应复用已有仓库，而不是报 ErrRepositoryAlreadyExists。
	repoAgain, err := EnsureGitRepo(dir)
	if err != nil {
		t.Fatalf("EnsureGitRepo reuse: %v", err)
	}
	if repoAgain == nil {
		t.Fatal("EnsureGitRepo reuse returned nil repository")
	}
	if _, err := repoAgain.Worktree(); err != nil {
		t.Fatalf("worktree on reused repo: %v", err)
	}

	// 目录内已有普通文件时也应能初始化。
	dir2 := filepath.Join(t.TempDir(), "script", "with-file")
	if err := os.MkdirAll(dir2, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir2, "main.py"), []byte("print('hi')\n"), 0o644); err != nil {
		t.Fatalf("write script: %v", err)
	}
	if _, err := EnsureGitRepo(dir2); err != nil {
		t.Fatalf("EnsureGitRepo with existing file: %v", err)
	}

	if _, err := git.PlainOpen(dir2); err != nil {
		t.Fatalf("repo not openable by go-git: %v", err)
	}
}

func TestCommitAll(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "script", "demo")
	repo, err := EnsureGitRepo(dir)
	if err != nil {
		t.Fatalf("EnsureGitRepo: %v", err)
	}
	identity := GitIdentity{Name: "gobrave", Email: "gobrave@123.com"}

	// 工作区无变更时不产生空提交。
	if committed, err := CommitAll(repo, "noop", identity); err != nil || committed {
		t.Fatalf("CommitAll clean worktree = (%v, %v), want (false, nil)", committed, err)
	}

	// 首次提交（HEAD 未出生）应成功创建根提交。
	if err := os.WriteFile(filepath.Join(dir, "main.py"), []byte("print('hi')\n"), 0o644); err != nil {
		t.Fatalf("write file: %v", err)
	}
	committed, err := CommitAll(repo, "feat: add main.py", identity)
	if err != nil {
		t.Fatalf("CommitAll first: %v", err)
	}
	if !committed {
		t.Fatal("CommitAll first = false, want true")
	}

	head, err := repo.Head()
	if err != nil {
		t.Fatalf("head: %v", err)
	}
	if want := plumbing.NewBranchReferenceName("main"); head.Name() != want {
		t.Fatalf("head branch = %s, want %s", head.Name(), want)
	}
	commit, err := repo.CommitObject(head.Hash())
	if err != nil {
		t.Fatalf("commit object: %v", err)
	}
	if commit.Message != "feat: add main.py" {
		t.Fatalf("commit message = %q", commit.Message)
	}
	if commit.Author.Name != identity.Name || commit.Author.Email != identity.Email {
		t.Fatalf("author = %s <%s>, want %s <%s>", commit.Author.Name, commit.Author.Email, identity.Name, identity.Email)
	}
	if len(commit.ParentHashes) != 0 {
		t.Fatalf("root commit parents = %v, want none", commit.ParentHashes)
	}

	// 修改文件后应产生第二个提交，并在 message 为空时使用默认文案。
	if err := os.WriteFile(filepath.Join(dir, "main.py"), []byte("print('hello')\n"), 0o644); err != nil {
		t.Fatalf("rewrite file: %v", err)
	}
	if committed, err := CommitAll(repo, "   ", identity); err != nil || !committed {
		t.Fatalf("CommitAll modified = (%v, %v), want (true, nil)", committed, err)
	}
	head, err = repo.Head()
	if err != nil {
		t.Fatalf("head after modify: %v", err)
	}
	commit, err = repo.CommitObject(head.Hash())
	if err != nil {
		t.Fatalf("commit object after modify: %v", err)
	}
	if commit.Message != defaultGitCommitMessage {
		t.Fatalf("default commit message = %q, want %q", commit.Message, defaultGitCommitMessage)
	}
	if len(commit.ParentHashes) != 1 {
		t.Fatalf("second commit parents = %v, want 1 parent", commit.ParentHashes)
	}

	// 身份为空必须报错，而不是写出没有 author 的提交。
	if _, err := CommitAll(repo, "x", GitIdentity{}); err == nil {
		t.Fatal("CommitAll with empty identity should fail")
	}
	if _, err := CommitAll(nil, "x", identity); err == nil {
		t.Fatal("CommitAll with nil repository should fail")
	}
}

func TestEnsureBareGitRepo(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "store", "script-1")

	repo, err := EnsureBareGitRepo(dir)
	if err != nil {
		t.Fatalf("EnsureBareGitRepo create: %v", err)
	}
	if repo == nil {
		t.Fatal("EnsureBareGitRepo returned nil repository")
	}
	// 裸仓库没有工作区：仓库文件直接位于 dir 下，不存在 .git 子目录。
	if _, err := os.Stat(filepath.Join(dir, "config")); err != nil {
		t.Fatalf("expected bare repository config file: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".git")); !os.IsNotExist(err) {
		t.Fatalf("bare repository should not have .git directory, stat err = %v", err)
	}
	cfg, err := repo.Config()
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	if !cfg.Core.IsBare {
		t.Fatal("expected Core.IsBare = true")
	}
	head, err := repo.Reference(plumbing.HEAD, false)
	if err != nil {
		t.Fatalf("read HEAD: %v", err)
	}
	if want := plumbing.NewBranchReferenceName("main"); head.Target() != want {
		t.Fatalf("bare default branch = %s, want %s", head.Target(), want)
	}

	// 二次调用应复用已有裸仓库。
	repoAgain, err := EnsureBareGitRepo(dir)
	if err != nil {
		t.Fatalf("EnsureBareGitRepo reuse: %v", err)
	}
	if repoAgain == nil {
		t.Fatal("EnsureBareGitRepo reuse returned nil repository")
	}

	// 非裸仓库或残留普通文件目录应被清空重建为裸仓库。
	nonBare := filepath.Join(t.TempDir(), "store", "legacy")
	if _, err := EnsureGitRepo(nonBare); err != nil {
		t.Fatalf("EnsureGitRepo: %v", err)
	}
	if err := os.WriteFile(filepath.Join(nonBare, "script.json"), []byte("{}"), 0o644); err != nil {
		t.Fatalf("write legacy file: %v", err)
	}
	if _, err := EnsureBareGitRepo(nonBare); err != nil {
		t.Fatalf("EnsureBareGitRepo over non-bare dir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(nonBare, "script.json")); !os.IsNotExist(err) {
		t.Fatalf("legacy worktree file should be removed, stat err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(nonBare, "config")); err != nil {
		t.Fatalf("expected bare repository config file: %v", err)
	}
}

// TestPushDirToRepoAndSyncWorktree 覆盖 publish/install 的完整链路：
// 脚本目录 push 到 store 裸仓库，再把 store 同步回脚本目录（clone 与 pull 两种情况）。
//
// 同时把 PATH 置空，确保本地仓库之间的 clone / push 完全由 go-git 进程内实现完成，
// 不依赖外部的 git-upload-pack / git-receive-pack（生产镜像是 debian-slim，未装 git）。
func TestPushDirToRepoAndSyncWorktree(t *testing.T) {
	ctx := context.Background()
	identity := GitIdentity{Name: "gobrave", Email: "gobrave@123.com"}
	t.Setenv("PATH", t.TempDir())

	root := t.TempDir()
	srcDir := filepath.Join(root, "script", "script-1")
	if _, err := EnsureGitRepo(srcDir); err != nil {
		t.Fatalf("EnsureGitRepo: %v", err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "main.R"), []byte("print('v1')\n"), 0o644); err != nil {
		t.Fatalf("write main.R: %v", err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "script.json"), []byte(`{"script_id":"script-1"}`), 0o644); err != nil {
		t.Fatalf("write script.json: %v", err)
	}

	srcRepo, err := git.PlainOpen(srcDir)
	if err != nil {
		t.Fatalf("open source repo: %v", err)
	}
	if _, err := CommitAll(srcRepo, "save script script-1", identity); err != nil {
		t.Fatalf("CommitAll: %v", err)
	}
	firstHead, err := srcRepo.Head()
	if err != nil {
		t.Fatalf("source head: %v", err)
	}

	storeDir := filepath.Join(root, "store", "script-1")
	if _, err := EnsureBareGitRepo(storeDir); err != nil {
		t.Fatalf("EnsureBareGitRepo: %v", err)
	}
	pushed, err := PushDirToRepo(ctx, srcDir, storeDir)
	if err != nil {
		t.Fatalf("PushDirToRepo: %v", err)
	}
	if !pushed {
		t.Fatal("PushDirToRepo first push should report pushed=true")
	}

	// 源仓库没有再提交时重复 push：远端已是同一个提交，应报 pushed=false 且不报错。
	pushed, err = PushDirToRepo(ctx, srcDir, storeDir)
	if err != nil {
		t.Fatalf("PushDirToRepo up-to-date should not fail: %v", err)
	}
	if pushed {
		t.Fatal("PushDirToRepo on unchanged source should report pushed=false")
	}

	// store 裸仓库应拿到与脚本目录一致的 main 分支。
	storeRepo, err := git.PlainOpen(storeDir)
	if err != nil {
		t.Fatalf("open store repo: %v", err)
	}
	storeRef, err := storeRepo.Reference(plumbing.NewBranchReferenceName("main"), true)
	if err != nil {
		t.Fatalf("store main ref: %v", err)
	}
	if storeRef.Hash() != firstHead.Hash() {
		t.Fatalf("store main = %s, want %s", storeRef.Hash(), firstHead.Hash())
	}

	// 目标目录不存在：应 clone 出工作区并带上 script.json。
	targetDir := filepath.Join(root, "install", "script-1")
	if err := SyncWorktreeFromRepo(ctx, targetDir, storeDir); err != nil {
		t.Fatalf("SyncWorktreeFromRepo clone: %v", err)
	}
	assertFileContent(t, filepath.Join(targetDir, "main.R"), "print('v1')\n")
	if _, err := os.Stat(filepath.Join(targetDir, "script.json")); err != nil {
		t.Fatalf("cloned script.json: %v", err)
	}
	if _, err := git.PlainOpen(targetDir); err != nil {
		t.Fatalf("cloned target is not a git repository: %v", err)
	}

	// 脚本目录继续提交并再次 push，store 分支应前移。
	if err := os.WriteFile(filepath.Join(srcDir, "main.R"), []byte("print('v2')\n"), 0o644); err != nil {
		t.Fatalf("rewrite main.R: %v", err)
	}
	if _, err := CommitAll(srcRepo, "save script script-1 v2", identity); err != nil {
		t.Fatalf("CommitAll v2: %v", err)
	}
	if pushed, err := PushDirToRepo(ctx, srcDir, storeDir); err != nil {
		t.Fatalf("PushDirToRepo v2: %v", err)
	} else if !pushed {
		t.Fatal("PushDirToRepo v2 should report pushed=true")
	}

	// 目标目录已有仓库：本地改动（含未提交修改）应被 pull 覆盖。
	if err := os.WriteFile(filepath.Join(targetDir, "local.txt"), []byte("local\n"), 0o644); err != nil {
		t.Fatalf("write local file: %v", err)
	}
	if err := os.WriteFile(filepath.Join(targetDir, "main.R"), []byte("print('local')\n"), 0o644); err != nil {
		t.Fatalf("modify tracked file: %v", err)
	}
	if err := SyncWorktreeFromRepo(ctx, targetDir, storeDir); err != nil {
		t.Fatalf("SyncWorktreeFromRepo pull: %v", err)
	}
	assertFileContent(t, filepath.Join(targetDir, "main.R"), "print('v2')\n")

	// 目标目录存在内容但不是 git 仓库（旧版本安装留下的普通文件目录）：
	// 应就地初始化仓库并覆盖为 store 内容，语义与 pull 一致。
	legacyDir := filepath.Join(root, "install", "legacy")
	if err := os.MkdirAll(legacyDir, 0o755); err != nil {
		t.Fatalf("mkdir legacy: %v", err)
	}
	if err := os.WriteFile(filepath.Join(legacyDir, "main.R"), []byte("print('legacy')\n"), 0o644); err != nil {
		t.Fatalf("write legacy main.R: %v", err)
	}
	if err := SyncWorktreeFromRepo(ctx, legacyDir, storeDir); err != nil {
		t.Fatalf("SyncWorktreeFromRepo on legacy dir: %v", err)
	}
	assertFileContent(t, filepath.Join(legacyDir, "main.R"), "print('v2')\n")
	if _, err := git.PlainOpen(legacyDir); err != nil {
		t.Fatalf("legacy dir was not adopted as a git repository: %v", err)
	}

	// 源仓库没有任何提交时不能 push。
	emptyDir := filepath.Join(root, "script", "empty")
	if _, err := EnsureGitRepo(emptyDir); err != nil {
		t.Fatalf("EnsureGitRepo empty: %v", err)
	}
	if _, err := PushDirToRepo(ctx, emptyDir, filepath.Join(root, "store", "empty")); err == nil {
		t.Fatal("PushDirToRepo with unborn HEAD should fail")
	}
}

func assertFileContent(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if string(got) != want {
		t.Fatalf("%s = %q, want %q", path, string(got), want)
	}
}

// TestPushDirToRepoForceOverwritesRemote 明确 PushDirToRepo 的冲突语义：
// 本地分支与远端分叉（非快进）时不会报错，而是直接用本地覆盖远端，远端独有的提交会被丢弃。
func TestPushDirToRepoForceOverwritesRemote(t *testing.T) {
	ctx := context.Background()
	identity := GitIdentity{Name: "gobrave", Email: "gobrave@123.com"}
	t.Setenv("PATH", t.TempDir())

	root := t.TempDir()
	commitFile := func(dir, name, content, message string) plumbing.Hash {
		t.Helper()
		if _, err := EnsureGitRepo(dir); err != nil {
			t.Fatalf("EnsureGitRepo %s: %v", dir, err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatalf("write %s/%s: %v", dir, name, err)
		}
		repo, err := git.PlainOpen(dir)
		if err != nil {
			t.Fatalf("open %s: %v", dir, err)
		}
		if _, err := CommitAll(repo, message, identity); err != nil {
			t.Fatalf("CommitAll %s: %v", dir, err)
		}
		return repoHeadHash(t, dir)
	}

	srcDir := filepath.Join(root, "script", "script-1")
	firstLocal := commitFile(srcDir, "main.R", "print('v1')\n", "v1")

	storeDir := filepath.Join(root, "store", "script-1")
	if _, err := EnsureBareGitRepo(storeDir); err != nil {
		t.Fatalf("EnsureBareGitRepo: %v", err)
	}
	if _, err := PushDirToRepo(ctx, srcDir, storeDir); err != nil {
		t.Fatalf("PushDirToRepo initial: %v", err)
	}
	if got := repoHeadHash(t, storeDir); got != firstLocal {
		t.Fatalf("store head = %s, want %s", got, firstLocal)
	}

	// 模拟"远端已有人推送"：从 store 克隆到别处，提交一个远端独有的提交再推回 store。
	otherDir := filepath.Join(root, "other")
	if err := SyncWorktreeFromRepo(ctx, otherDir, storeDir); err != nil {
		t.Fatalf("SyncWorktreeFromRepo other: %v", err)
	}
	remoteOnly := commitFile(otherDir, "remote.txt", "remote only\n", "remote only")
	if _, err := PushDirToRepo(ctx, otherDir, storeDir); err != nil {
		t.Fatalf("PushDirToRepo remote: %v", err)
	}
	if got := repoHeadHash(t, storeDir); got != remoteOnly {
		t.Fatalf("store head = %s, want %s", got, remoteOnly)
	}

	// 本地独立提交一个与 remoteOnly 分叉的提交（两者无祖先关系），再 push：
	// 非快进更新不应报错，本地应直接覆盖远端。
	localHead := commitFile(srcDir, "main.R", "print('v2')\n", "v2")
	if localHead == remoteOnly {
		t.Fatal("expected local and remote heads to diverge")
	}
	if _, err := PushDirToRepo(ctx, srcDir, storeDir); err != nil {
		t.Fatalf("PushDirToRepo on diverged history should force-update, got: %v", err)
	}
	if got := repoHeadHash(t, storeDir); got != localHead {
		t.Fatalf("store head after conflicting push = %s, want local %s", got, localHead)
	}

	// 远端独有内容应被本地内容完全替换。
	checkDir := filepath.Join(root, "check")
	if err := SyncWorktreeFromRepo(ctx, checkDir, storeDir); err != nil {
		t.Fatalf("SyncWorktreeFromRepo check: %v", err)
	}
	assertFileContent(t, filepath.Join(checkDir, "main.R"), "print('v2')\n")
	if _, err := os.Stat(filepath.Join(checkDir, "remote.txt")); !os.IsNotExist(err) {
		t.Fatalf("remote-only file should be gone after force push, stat err = %v", err)
	}
}

func repoHeadHash(t *testing.T, dir string) plumbing.Hash {
	t.Helper()
	repo, err := git.PlainOpen(dir)
	if err != nil {
		t.Fatalf("open %s: %v", dir, err)
	}
	head, err := repo.Head()
	if err != nil {
		t.Fatalf("head %s: %v", dir, err)
	}
	return head.Hash()
}

// TestFetchBareRepoFromRemote 覆盖「裸仓库 pull」的语义（ReDownloadStore 用）：
// 裸仓库没有工作区，不能 Worktree().Pull，fetch 唯一远程源 origin 后本地分支应跟到远端同名分支，
// 且无更新时返回 git.NoErrAlreadyUpToDate（与 PullContext 一致）。
func TestFetchBareRepoFromRemote(t *testing.T) {
	ctx := context.Background()
	identity := GitIdentity{Name: "gobrave", Email: "gobrave@123.com"}
	// 只用进程内 file 传输：裸仓库之间不需要外部 git 可执行文件。
	t.Setenv("PATH", t.TempDir())

	root := t.TempDir()
	originDir := filepath.Join(root, "script", "script-1")
	originRepo, err := EnsureGitRepo(originDir)
	if err != nil {
		t.Fatalf("EnsureGitRepo: %v", err)
	}
	if err := os.WriteFile(filepath.Join(originDir, "main.R"), []byte("print('v1')\n"), 0o644); err != nil {
		t.Fatalf("write main.R: %v", err)
	}
	if _, err := CommitAll(originRepo, "v1", identity); err != nil {
		t.Fatalf("CommitAll v1: %v", err)
	}

	// publish 产物：远端裸仓库。
	storeDir := filepath.Join(root, "store", "script-1")
	if _, err := EnsureBareGitRepo(storeDir); err != nil {
		t.Fatalf("EnsureBareGitRepo: %v", err)
	}
	if _, err := PushDirToRepo(ctx, originDir, storeDir); err != nil {
		t.Fatalf("PushDirToRepo v1: %v", err)
	}

	// DownloadStore 产物：从远端裸克隆出来的 store 裸仓库（origin 即上游）。
	cloneDir := filepath.Join(root, "download", "script-1")
	if _, err := git.PlainCloneContext(ctx, cloneDir, true, &git.CloneOptions{URL: storeDir}); err != nil {
		t.Fatalf("bare clone: %v", err)
	}
	cloneRepo, err := git.PlainOpen(cloneDir)
	if err != nil {
		t.Fatalf("open cloned repo: %v", err)
	}
	if _, err := cloneRepo.Worktree(); err == nil {
		t.Fatal("cloneDir should be a bare repository without worktree")
	}
	if got := repoHeadHash(t, cloneDir); got != repoHeadHash(t, storeDir) {
		t.Fatalf("cloned head = %s, want %s", got, repoHeadHash(t, storeDir))
	}

	// 远端无新提交：报告“已是最新”，不报错。
	if err := FetchBareRepoFromRemote(ctx, cloneDir, ProxySettings{}, GitCredentials{}); !errors.Is(err, git.NoErrAlreadyUpToDate) {
		t.Fatalf("fetch without changes = %v, want NoErrAlreadyUpToDate", err)
	}

	// 源更新并再次 push 到远端后，从 origin 拉取应把本地分支前移，且文件内容随之更新。
	if err := os.WriteFile(filepath.Join(originDir, "main.R"), []byte("print('v2')\n"), 0o644); err != nil {
		t.Fatalf("rewrite main.R: %v", err)
	}
	if _, err := CommitAll(originRepo, "v2", identity); err != nil {
		t.Fatalf("CommitAll v2: %v", err)
	}
	if _, err := PushDirToRepo(ctx, originDir, storeDir); err != nil {
		t.Fatalf("PushDirToRepo v2: %v", err)
	}

	if err := FetchBareRepoFromRemote(ctx, cloneDir, ProxySettings{}, GitCredentials{}); err != nil {
		t.Fatalf("FetchBareRepoFromRemote: %v", err)
	}
	if got, want := repoHeadHash(t, cloneDir), repoHeadHash(t, storeDir); got != want {
		t.Fatalf("cloned head after fetch = %s, want %s", got, want)
	}
	content, err := ReadFileFromGitRepo(cloneDir, "main.R")
	if err != nil {
		t.Fatalf("ReadFileFromGitRepo: %v", err)
	}
	if string(content) != "print('v2')\n" {
		t.Fatalf("main.R after fetch = %q, want v2", string(content))
	}

	// 此时已无更新。
	if err := FetchBareRepoFromRemote(ctx, cloneDir, ProxySettings{}, GitCredentials{}); !errors.Is(err, git.NoErrAlreadyUpToDate) {
		t.Fatalf("second fetch = %v, want NoErrAlreadyUpToDate", err)
	}

	// 源再次更新后也应拉到最新。
	if err := os.WriteFile(filepath.Join(originDir, "main.R"), []byte("print('v3')\n"), 0o644); err != nil {
		t.Fatalf("rewrite main.R to v3: %v", err)
	}
	if _, err := CommitAll(originRepo, "v3", identity); err != nil {
		t.Fatalf("CommitAll v3: %v", err)
	}
	if _, err := PushDirToRepo(ctx, originDir, storeDir); err != nil {
		t.Fatalf("PushDirToRepo v3: %v", err)
	}
	if err := FetchBareRepoFromRemote(ctx, cloneDir, ProxySettings{}, GitCredentials{}); err != nil {
		t.Fatalf("FetchBareRepoFromRemote: %v", err)
	}
	content, err = ReadFileFromGitRepo(cloneDir, "main.R")
	if err != nil {
		t.Fatalf("ReadFileFromGitRepo v3: %v", err)
	}
	if string(content) != "print('v3')\n" {
		t.Fatalf("main.R after default fetch = %q, want v3", string(content))
	}
}

// TestFindFileInGitRepo 覆盖裸仓库内的文件名查找：根目录优先，其次任意层级（忽略大小写）。
func TestFindFileInGitRepo(t *testing.T) {
	srcDir := filepath.Join(t.TempDir(), "src")
	repo, err := EnsureGitRepo(srcDir)
	if err != nil {
		t.Fatalf("EnsureGitRepo: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(srcDir, "script", "s1"), 0o755); err != nil {
		t.Fatalf("mkdir nested: %v", err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "Script.JSON"), []byte(`{"script_id":"root"}`), 0o644); err != nil {
		t.Fatalf("write root file: %v", err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "script", "s1", "script.json"), []byte(`{"script_id":"nested"}`), 0o644); err != nil {
		t.Fatalf("write nested file: %v", err)
	}
	if _, err := CommitAll(repo, "init", GitIdentity{Name: "gobrave", Email: "gobrave@123.com"}); err != nil {
		t.Fatalf("CommitAll: %v", err)
	}

	// 根目录（忽略大小写）命中，不会命中嵌套同名文件。
	relPath, err := FindFileInGitRepo(srcDir, "script.json")
	if err != nil {
		t.Fatalf("FindFileInGitRepo root: %v", err)
	}
	if relPath != "Script.JSON" {
		t.Fatalf("relPath = %s, want root Script.JSON", relPath)
	}

	// 只有嵌套文件时返回嵌套相对路径。
	nestedDir := filepath.Join(t.TempDir(), "nested-src")
	nestedRepo, err := EnsureGitRepo(nestedDir)
	if err != nil {
		t.Fatalf("EnsureGitRepo nested: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(nestedDir, "a", "b"), 0o755); err != nil {
		t.Fatalf("mkdir a/b: %v", err)
	}
	if err := os.WriteFile(filepath.Join(nestedDir, "a", "b", "workflow.json"), []byte(`{"workflow_id":"wf"}`), 0o644); err != nil {
		t.Fatalf("write nested workflow.json: %v", err)
	}
	if _, err := CommitAll(nestedRepo, "init", GitIdentity{Name: "gobrave", Email: "gobrave@123.com"}); err != nil {
		t.Fatalf("CommitAll nested: %v", err)
	}
	if relPath, err = FindFileInGitRepo(nestedDir, "workflow.json"); err != nil {
		t.Fatalf("FindFileInGitRepo nested: %v", err)
	} else if relPath != "a/b/workflow.json" {
		t.Fatalf("relPath = %s, want a/b/workflow.json", relPath)
	}

	// 找不到 / 不是仓库：都要报错而不是返回空路径。
	if _, err := FindFileInGitRepo(nestedDir, "missing.json"); err == nil {
		t.Fatal("FindFileInGitRepo on missing file should fail")
	}
	if _, err := FindFileInGitRepo(filepath.Join(t.TempDir(), "not-a-repo"), "workflow.json"); err == nil {
		t.Fatal("FindFileInGitRepo on non-repository should fail")
	}
}

// TestStoreBranchFollowsPublishAndInstall 固定「分支跟随」约定：
//
//   - publish：store 的分支跟随工作目录（publish(dev) => store 变成 dev），并切换 store 的 HEAD；
//     换分支发布后读出的是新内容，旧分支按约定保留不删；
//   - install：目标目录的分支跟随 store（并切换 HEAD），目标目录已存在时同样生效；
//   - 历史遗留的坏 store（HEAD 悬挂在 main、内容在 master 上）在读取与安装时都能自愈。
func TestStoreBranchFollowsPublishAndInstall(t *testing.T) {
	ctx := context.Background()
	identity := GitIdentity{Name: "gobrave", Email: "gobrave@123.com"}
	t.Setenv("PATH", t.TempDir())

	root := t.TempDir()
	// sourceWithBranch 建一个指定分支的脚本目录，并提交一个 script.json。
	sourceWithBranch := func(name, branch, content string) string {
		t.Helper()
		dir := filepath.Join(root, "script", name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
		repo, err := git.PlainInitWithOptions(dir, &git.PlainInitOptions{
			InitOptions: git.InitOptions{DefaultBranch: plumbing.NewBranchReferenceName(branch)},
		})
		if err != nil {
			t.Fatalf("init %s: %v", dir, err)
		}
		if err := os.WriteFile(filepath.Join(dir, "script.json"), []byte(content), 0o644); err != nil {
			t.Fatalf("write script.json: %v", err)
		}
		if _, err := CommitAll(repo, "init "+branch, identity); err != nil {
			t.Fatalf("CommitAll %s: %v", dir, err)
		}
		return dir
	}
	branchOf := func(dir string) string {
		t.Helper()
		repo, err := git.PlainOpen(dir)
		if err != nil {
			t.Fatalf("open %s: %v", dir, err)
		}
		head, err := repo.Head()
		if err != nil {
			t.Fatalf("head %s: %v", dir, err)
		}
		return head.Name().Short()
	}

	storeDir := filepath.Join(root, "store", "script-1")
	if _, err := EnsureBareGitRepo(storeDir); err != nil {
		t.Fatalf("EnsureBareGitRepo: %v", err)
	}

	// 1) publish(dev)：store 的分支跟随成 dev，导出文件立刻可读。
	devDir := sourceWithBranch("dev-src", "dev", `{"script_id":"s1","v":"dev"}`)
	if pushed, err := PushDirToRepo(ctx, devDir, storeDir); err != nil || !pushed {
		t.Fatalf("PushDirToRepo dev = (%v, %v), want (true, nil)", pushed, err)
	}
	if got := branchOf(storeDir); got != "dev" {
		t.Fatalf("store branch after publish(dev) = %q, want dev", got)
	}
	assertStoreScriptJSON(t, storeDir, `{"script_id":"s1","v":"dev"}`)

	// 2) install 到不存在的目标目录：分支跟随 store(dev)。
	targetDir := filepath.Join(root, "install", "s1")
	if err := SyncWorktreeFromRepo(ctx, targetDir, storeDir); err != nil {
		t.Fatalf("SyncWorktreeFromRepo clone: %v", err)
	}
	if got := branchOf(targetDir); got != "dev" {
		t.Fatalf("installed branch = %q, want dev", got)
	}
	assertFileContent(t, filepath.Join(targetDir, "script.json"), `{"script_id":"s1","v":"dev"}`)

	// 3) 换成 main 分支再发布：store 切到 main，读出的是新内容（不是留在 dev 上的旧内容）。
	mainDir := sourceWithBranch("main-src", "main", `{"script_id":"s1","v":"main"}`)
	if _, err := PushDirToRepo(ctx, mainDir, storeDir); err != nil {
		t.Fatalf("PushDirToRepo main: %v", err)
	}
	if got := branchOf(storeDir); got != "main" {
		t.Fatalf("store branch after publish(main) = %q, want main", got)
	}
	assertStoreScriptJSON(t, storeDir, `{"script_id":"s1","v":"main"}`)

	// 旧分支保留不删（约定如此，install 之后仍可能有人按名字回溯）。
	storeRepo, err := git.PlainOpen(storeDir)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	if _, err := storeRepo.Reference(plumbing.NewBranchReferenceName("dev"), true); err != nil {
		t.Fatalf("unused branch dev should be kept: %v", err)
	}

	// 4) install 到已存在且分支为 dev 的目标目录：应切到 store 的 main 并覆盖内容。
	if err := SyncWorktreeFromRepo(ctx, targetDir, storeDir); err != nil {
		t.Fatalf("SyncWorktreeFromRepo pull: %v", err)
	}
	if got := branchOf(targetDir); got != "main" {
		t.Fatalf("target branch after install = %q, want main", got)
	}
	assertFileContent(t, filepath.Join(targetDir, "script.json"), `{"script_id":"s1","v":"main"}`)

	// 5) 历史遗留的坏 store：HEAD 悬挂在 main（不存在），内容在 master 上。
	legacyStore := filepath.Join(root, "store", "legacy")
	if _, err := EnsureBareGitRepo(legacyStore); err != nil {
		t.Fatalf("EnsureBareGitRepo legacy: %v", err)
	}
	legacySrc := sourceWithBranch("legacy-src", "master", `{"script_id":"s-legacy"}`)
	if _, err := PushDirToRepo(ctx, legacySrc, legacyStore); err != nil {
		t.Fatalf("PushDirToRepo legacy: %v", err)
	}
	legacyRepo, err := git.PlainOpen(legacyStore)
	if err != nil {
		t.Fatalf("open legacy store: %v", err)
	}
	if err := legacyRepo.Storer.SetReference(plumbing.NewSymbolicReference(plumbing.HEAD, plumbing.NewBranchReferenceName("main"))); err != nil {
		t.Fatalf("hang legacy HEAD: %v", err)
	}
	if _, err := legacyRepo.Head(); !errors.Is(err, plumbing.ErrReferenceNotFound) {
		t.Fatalf("legacy Head() err = %v, want reference not found", err)
	}
	// 读取侧应回退到实际分支 master，而不是报 reference not found。
	assertStoreScriptJSON(t, legacyStore, `{"script_id":"s-legacy"}`)
	// 安装也应成功，并且目标目录分支跟随实际分支 master。
	legacyTarget := filepath.Join(root, "install", "legacy")
	if err := SyncWorktreeFromRepo(ctx, legacyTarget, legacyStore); err != nil {
		t.Fatalf("SyncWorktreeFromRepo legacy: %v", err)
	}
	if got := branchOf(legacyTarget); got != "master" {
		t.Fatalf("legacy install branch = %q, want master", got)
	}
	// 再次 publish 会把坏 store 的 HEAD 修正到发布分支。
	if _, err := PushDirToRepo(ctx, legacySrc, legacyStore); err != nil {
		t.Fatalf("PushDirToRepo legacy again: %v", err)
	}
	if got := branchOf(legacyStore); got != "master" {
		t.Fatalf("legacy store branch after republish = %q, want master", got)
	}
}

// assertStoreScriptJSON 从 store 裸仓库当前分支读取 script.json 并比对内容。
func assertStoreScriptJSON(t *testing.T, storeDir, want string) {
	t.Helper()
	relPath, err := FindFileInGitRepo(storeDir, "script.json")
	if err != nil {
		t.Fatalf("FindFileInGitRepo %s: %v", storeDir, err)
	}
	content, err := ReadFileFromGitRepo(storeDir, relPath)
	if err != nil {
		t.Fatalf("ReadFileFromGitRepo %s: %v", storeDir, err)
	}
	if string(content) != want {
		t.Fatalf("store script.json = %q, want %q", string(content), want)
	}
}

// TestFetchBareRepoFromRemoteRequiresSameBranch 覆盖「检查更新只操作 store 当前分支」：
// store 分支被 publish 改成 dev 后，远端只有 main（没有 dev），拉取应直接报错且不改动 store；
// 把 dev 推到 origin 后再拉取才成功，并且全程不切换分支。
func TestFetchBareRepoFromRemoteRequiresSameBranch(t *testing.T) {
	ctx := context.Background()
	identity := GitIdentity{Name: "gobrave", Email: "gobrave@123.com"}
	t.Setenv("PATH", t.TempDir())

	root := t.TempDir()
	// 上游：只有 main 分支的裸仓库（模拟 GitHub 上默认分支为 main 的仓库）。
	upstreamSrc := filepath.Join(root, "upstream-src")
	if _, err := EnsureGitRepo(upstreamSrc); err != nil {
		t.Fatalf("EnsureGitRepo: %v", err)
	}
	if err := os.WriteFile(filepath.Join(upstreamSrc, "script.json"), []byte(`{"v":"upstream"}`), 0o644); err != nil {
		t.Fatalf("write script.json: %v", err)
	}
	upstreamRepo, err := git.PlainOpen(upstreamSrc)
	if err != nil {
		t.Fatalf("open upstream src: %v", err)
	}
	if _, err := CommitAll(upstreamRepo, "upstream", identity); err != nil {
		t.Fatalf("CommitAll upstream: %v", err)
	}
	upstream := filepath.Join(root, "upstream.git")
	if _, err := EnsureBareGitRepo(upstream); err != nil {
		t.Fatalf("EnsureBareGitRepo upstream: %v", err)
	}
	if _, err := PushDirToRepo(ctx, upstreamSrc, upstream); err != nil {
		t.Fatalf("PushDirToRepo upstream: %v", err)
	}

	// DownloadStore 产物：从上游裸克隆出来的 store（origin 指向上游，分支 main）。
	storeDir := filepath.Join(root, "store", "script-1")
	if _, err := git.PlainCloneContext(ctx, storeDir, true, &git.CloneOptions{URL: upstream}); err != nil {
		t.Fatalf("bare clone store: %v", err)
	}

	// 本地 publish(dev)：store 的分支变成 dev，内容也换成 dev，但上游仍然只有 main。
	devSrc := filepath.Join(root, "dev-src")
	if err := os.MkdirAll(devSrc, 0o755); err != nil {
		t.Fatalf("mkdir dev-src: %v", err)
	}
	devRepo, err := git.PlainInitWithOptions(devSrc, &git.PlainInitOptions{
		InitOptions: git.InitOptions{DefaultBranch: plumbing.NewBranchReferenceName("dev")},
	})
	if err != nil {
		t.Fatalf("init dev-src: %v", err)
	}
	if err := os.WriteFile(filepath.Join(devSrc, "script.json"), []byte(`{"v":"dev"}`), 0o644); err != nil {
		t.Fatalf("write dev script.json: %v", err)
	}
	if _, err := CommitAll(devRepo, "dev", identity); err != nil {
		t.Fatalf("CommitAll dev: %v", err)
	}
	if _, err := PushDirToRepo(ctx, devSrc, storeDir); err != nil {
		t.Fatalf("PushDirToRepo dev: %v", err)
	}
	assertStoreScriptJSON(t, storeDir, `{"v":"dev"}`)

	// 远端没有 dev 分支：检查更新应报错，且 store 分支/内容保持不变（不跟随 main）。
	if err := FetchBareRepoFromRemote(ctx, storeDir, ProxySettings{}, GitCredentials{}); err == nil {
		t.Fatal("FetchBareRepoFromRemote with missing branch should fail")
	}
	storeRepo, err := git.PlainOpen(storeDir)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	head, err := storeRepo.Head()
	if err != nil {
		t.Fatalf("store head: %v", err)
	}
	if got := head.Name().Short(); got != "dev" {
		t.Fatalf("store branch after failed fetch = %q, want dev", got)
	}
	assertStoreScriptJSON(t, storeDir, `{"v":"dev"}`)

	// 把 store 当前分支 dev 推到 origin 后，检查更新应成功并保持在 dev。
	if _, _, err := PushBareRepoToRemote(ctx, storeDir, ProxySettings{}, GitCredentials{}); err != nil {
		t.Fatalf("PushBareRepoToRemote: %v", err)
	}
	if err := FetchBareRepoFromRemote(ctx, storeDir, ProxySettings{}, GitCredentials{}); !errors.Is(err, git.NoErrAlreadyUpToDate) {
		t.Fatalf("fetch after push = %v, want NoErrAlreadyUpToDate", err)
	}
	headed, err := storeRepo.Head()
	if err != nil {
		t.Fatalf("store head: %v", err)
	}
	if got := headed.Name().Short(); got != "dev" {
		t.Fatalf("store branch after fetch = %q, want dev", got)
	}
	assertStoreScriptJSON(t, storeDir, `{"v":"dev"}`)
}

// redactGitURLCredentials 必须抹掉 http(s) 地址里的密码（token），否则它会随错误信息/
// 接口 details 泄出；用户名与其它地址形态保持原样。
func TestRedactGitURLCredentials(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "https password is stripped",
			in:   "https://alice:ghp_secret@github.com/owner/repo.git",
			want: "https://alice@github.com/owner/repo.git",
		},
		{
			name: "https without credentials is unchanged",
			in:   "https://github.com/owner/repo.git",
			want: "https://github.com/owner/repo.git",
		},
		{
			name: "ssh scp-like url is unchanged",
			in:   "git@gitee.com:owner/repo.git",
			want: "git@gitee.com:owner/repo.git",
		},
		{
			name: "local path is unchanged",
			in:   "/tmp/store/remote.git",
			want: "/tmp/store/remote.git",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := redactGitURLCredentials(tc.in); got != tc.want {
				t.Fatalf("redactGitURLCredentials(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

// ResolveGitAuth 的契约：
//   - 本地路径 / file:// / 不带凭据的 https 一律返回 nil（匿名），绝不能带空 BasicAuth；
//   - 带凭据的 https 返回 BasicAuth；
//   - ssh **永远不返回 nil**：nil 会让 go-git 回落到 ssh-agent 并报出
//     “error creating SSH agent: SSH_AUTH_SOCK not-specified”，而 ssh 取不到凭据时
//     必须给出可操作的错误。
func TestResolveGitAuth(t *testing.T) {
	// 隔离环境：默认私钥不存在、没有 ssh-agent、没有显式私钥。
	t.Setenv("HOME", t.TempDir())
	t.Setenv(envSSHAuthSock, "")
	t.Setenv(envGitSSHKey, "")
	t.Setenv(envGitSSHKeyPassphrase, "")

	for _, raw := range []string{
		"",
		"https://github.com/owner/repo.git",
		"/tmp/store/remote.git",
		"file:///tmp/store/remote.git",
	} {
		auth, err := ResolveGitAuth(raw)
		if err != nil {
			t.Fatalf("ResolveGitAuth(%q) error = %v", raw, err)
		}
		if auth != nil {
			t.Fatalf("ResolveGitAuth(%q) = %v, want nil (anonymous)", raw, auth)
		}
	}

	auth, err := ResolveGitAuth("https://alice:ghp_secret@github.com/owner/repo.git")
	if err != nil {
		t.Fatalf("ResolveGitAuth(https with creds) error = %v", err)
	}
	basic, ok := auth.(*githttp.BasicAuth)
	if !ok {
		t.Fatalf("ResolveGitAuth(https with creds) = %T, want *http.BasicAuth", auth)
	}
	if basic.Username != "alice" || basic.Password != "ghp_secret" {
		t.Fatalf("basic auth = %s/%s, want alice/ghp_secret", basic.Username, basic.Password)
	}

	// ssh 且完全没有可用凭据：必须报错，不能返回 nil（nil 会触发 go-git 的 agent 回落）。
	if _, err := ResolveGitAuth("git@github.com:owner/repo.git"); err == nil {
		t.Fatal("ResolveGitAuth(ssh without credentials) = nil error, want actionable error")
	}
}

// TestResolveGitAuthWithCredentials 覆盖配置下发的 Personal Access Token：
// https 地址本身不带用户名时用配置凭据组 BasicAuth，地址自带凭据时以地址为准；
// token 为空 / 本地路径时仍是匿名。
func TestResolveGitAuthWithCredentials(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv(envSSHAuthSock, "")
	t.Setenv(envGitSSHKey, "")

	creds := GitCredentials{Token: "ghp_secret"}
	auth, err := ResolveGitAuthWithCredentials("https://github.com/owner/repo.git", creds)
	if err != nil {
		t.Fatalf("ResolveGitAuthWithCredentials error = %v", err)
	}
	basic, ok := auth.(*githttp.BasicAuth)
	if !ok {
		t.Fatalf("ResolveGitAuthWithCredentials = %T, want *http.BasicAuth", auth)
	}
	if basic.Username != defaultGitTokenUsername || basic.Password != "ghp_secret" {
		t.Fatalf("basic auth = %s/%s, want %s/ghp_secret", basic.Username, basic.Password, defaultGitTokenUsername)
	}

	// 显式用户名（gitee 等要求账号名的平台）。
	auth, err = ResolveGitAuthWithCredentials("https://gitee.com/owner/repo.git", GitCredentials{Username: "alice", Token: "token"})
	if err != nil {
		t.Fatalf("ResolveGitAuthWithCredentials(gitee) error = %v", err)
	}
	if basic, ok = auth.(*githttp.BasicAuth); !ok || basic.Username != "alice" || basic.Password != "token" {
		t.Fatalf("gitee basic auth = %#v, want alice/token", auth)
	}

	// 地址自带凭据时以地址为准（配置不覆盖单个仓库的凭据）。
	auth, err = ResolveGitAuthWithCredentials("https://bob:embedded@github.com/owner/repo.git", creds)
	if err != nil {
		t.Fatalf("ResolveGitAuthWithCredentials(embedded) error = %v", err)
	}
	if basic, ok = auth.(*githttp.BasicAuth); !ok || basic.Username != "bob" || basic.Password != "embedded" {
		t.Fatalf("embedded basic auth = %#v, want bob/embedded", auth)
	}

	// 本地路径忽略配置凭据，保持匿名（单测/本地远端不受影响）。
	if auth, err := ResolveGitAuthWithCredentials("/tmp/remote.git", creds); err != nil || auth != nil {
		t.Fatalf("local path auth = %v (err=%v), want nil", auth, err)
	}

	// token 为空：仍然匿名，不能带空密码的 BasicAuth。
	for _, raw := range []string{"https://github.com/owner/repo.git", "/tmp/remote.git", "file:///tmp/remote.git"} {
		auth, err := ResolveGitAuthWithCredentials(raw, GitCredentials{})
		if err != nil {
			t.Fatalf("ResolveGitAuthWithCredentials(%q) error = %v", raw, err)
		}
		if auth != nil {
			t.Fatalf("ResolveGitAuthWithCredentials(%q) = %v, want nil (anonymous)", raw, auth)
		}
	}
}

// TestResolveGitAuthSSHKeyFile 覆盖 ssh 的三种取密钥方式：显式 $GIT_SSH_KEY、
// ~/.ssh 下的默认私钥、地址里的用户名。
func TestResolveGitAuthSSHKeyFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv(envSSHAuthSock, "")
	t.Setenv(envGitSSHKeyPassphrase, "")

	// 1) $GIT_SSH_KEY 指定的私钥优先，用户名取 ssh 地址里的用户。
	explicitKey := writeTestSSHKey(t, t.TempDir(), "id_ed25519")
	t.Setenv(envGitSSHKey, explicitKey)
	keys := mustSSHKeyAuth(t, "alice@github.com:owner/repo.git")
	if keys.User != "alice" {
		t.Fatalf("ssh user = %q, want alice (from address)", keys.User)
	}
	if keys.HostKeyCallback == nil {
		t.Fatal("HostKeyCallback is nil: go-git would fail when known_hosts is missing")
	}

	// 2) 地址没写用户名时用默认 ssh 用户（GitHub / Gitee 都是 git）。
	if keys := mustSSHKeyAuth(t, "git@github.com:owner/repo.git"); keys.User != defaultSSHUser {
		t.Fatalf("default ssh user = %q, want %q", keys.User, defaultSSHUser)
	}

	// 3) 未配置 $GIT_SSH_KEY 时回退 ~/.ssh 默认私钥（bash 里能直接 push 靠的就是它）。
	t.Setenv(envGitSSHKey, "")
	sshDir := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		t.Fatalf("create ~/.ssh: %v", err)
	}
	writeTestSSHKey(t, sshDir, "id_ed25519")
	mustSSHKeyAuth(t, "git@github.com:owner/repo.git")

	// 4) 显式配置的私钥读不到时必须报错，而不是悄悄换用别的凭据。
	t.Setenv(envGitSSHKey, filepath.Join(t.TempDir(), "missing_key"))
	if _, err := ResolveGitAuth("git@github.com:owner/repo.git"); err == nil {
		t.Fatalf("ResolveGitAuth(%s=missing) = nil error, want error", envGitSSHKey)
	}
}

func mustSSHKeyAuth(t *testing.T, rawURL string) *gitssh.PublicKeys {
	t.Helper()
	auth, err := ResolveGitAuth(rawURL)
	if err != nil {
		t.Fatalf("ResolveGitAuth(%q) error = %v", rawURL, err)
	}
	keys, ok := auth.(*gitssh.PublicKeys)
	if !ok {
		t.Fatalf("ResolveGitAuth(%q) = %T, want *ssh.PublicKeys", rawURL, auth)
	}
	return keys
}

// writeTestSSHKey 生成一个未加密的 ed25519 私钥文件（OpenSSH 格式）。
func writeTestSSHKey(t *testing.T, dir, name string) string {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate ed25519 key: %v", err)
	}
	block, err := gossh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatalf("marshal private key: %v", err)
	}
	keyPath := filepath.Join(dir, name)
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatalf("write private key: %v", err)
	}
	return keyPath
}
