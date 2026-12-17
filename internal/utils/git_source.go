package utils

import (
	"fmt"
	"net/url"
	"strings"
)

// RemoteSource 描述 store 的远程下载来源。
//
// 普通 git 地址（仓库根）的 Ref 与 SubPath 为空；GitHub / Gitee / GitLab 的
// 目录页地址（例如 https://github.com/<owner>/<repo>/tree/<ref>/<subpath>）会被
// 拆分成可 clone 的 CloneURL + Ref + SubPath，下载时只取该子目录的内容。
type RemoteSource struct {
	// OriginalURL 是调用方传入的原始地址（保留 /tree/... 形态，用于记录 origin）。
	OriginalURL string
	// CloneURL 是可以直接 clone 的仓库地址（去掉 /tree/... 部分，保留内嵌凭据）。
	CloneURL string
	// Ref 是分支 / tag / 提交号；空表示使用仓库默认分支。
	Ref string
	// SubPath 是仓库内的子目录（"/" 分隔）；空表示仓库根目录。
	SubPath string
	// RepoPath 是 "<owner>/<repo>"，用于 store 默认展示名。
	RepoPath string
}

// IsTreeSource 表示该来源指向仓库内某个 ref（可能还带子目录），
// 不能直接用普通 git fetch 同步，需要重新抽取内容。
func (s *RemoteSource) IsTreeSource() bool {
	if s == nil {
		return false
	}
	return strings.TrimSpace(s.Ref) != "" || strings.TrimSpace(s.SubPath) != ""
}

// ParseRemoteSourceURL 解析 store 下载地址。
//
// 支持两类地址：
//   - 普通 git 地址：ssh（git@host:owner/repo.git）、http(s) 仓库地址、本地路径；
//   - 目录页地址：https://<host>/<owner>/<repo>/tree/<ref>[/<subpath>]
//     （GitHub / Gitee 形态，以及 GitLab 的 /-/tree/ 形态），
//     以及测试用的 file:///abs/repo/tree/<ref>[/<subpath>]。
//
// 返回的 CloneURL 一定是可 clone 的仓库地址；RepoPath 与 RepoPathFromGitURL 口径一致。
func ParseRemoteSourceURL(rawURL string) (*RemoteSource, error) {
	original := strings.TrimSpace(rawURL)
	if original == "" {
		return nil, fmt.Errorf("url is empty")
	}

	// scp 形态的 ssh 地址（git@host:owner/repo.git）不支持目录页语法。
	if !strings.HasPrefix(original, "git@") {
		if parsed, err := url.Parse(original); err == nil {
			switch strings.ToLower(parsed.Scheme) {
			case "http", "https":
				source, matched, treeErr := parseWebTreeURL(parsed)
				if matched {
					if treeErr != nil {
						return nil, treeErr
					}
					return source, nil
				}
			case "file":
				if source, ok, treeErr := parseFileTreeURL(parsed); ok {
					if treeErr != nil {
						return nil, treeErr
					}
					return source, nil
				}
			}
		}
	}

	repoPath, err := RepoPathFromGitURL(original)
	if err != nil {
		return nil, err
	}
	return &RemoteSource{
		OriginalURL: original,
		CloneURL:    original,
		RepoPath:    repoPath,
	}, nil
}

// parseWebTreeURL 尝试按 http(s) 目录页地址解析。
//
// 命中目录页形态时 matched=true（即使后续校验失败也返回错误，避免退化成普通地址解析）。
func parseWebTreeURL(u *url.URL) (*RemoteSource, bool, error) {
	segments := splitPathSegments(u.Path)

	var owner, repo, ref string
	var subSegments []string
	switch {
	case len(segments) >= 4 && segments[2] == "tree":
		// GitHub / Gitee: /<owner>/<repo>/tree/<ref>[/...]
		owner, repo, ref, subSegments = segments[0], segments[1], segments[3], segments[4:]
	case len(segments) >= 5 && segments[2] == "-" && segments[3] == "tree":
		// GitLab: /<owner>/<repo>/-/tree/<ref>[/...]
		owner, repo, ref, subSegments = segments[0], segments[1], segments[4], segments[5:]
	default:
		return nil, false, nil
	}

	if !isSafeURLSegment(owner) || !isSafeURLSegment(repo) || !isSafeURLSegment(ref) {
		return nil, true, fmt.Errorf("invalid repository tree url: %s", u.String())
	}

	cloneURL := *u
	cloneURL.Path = "/" + owner + "/" + repo
	cloneURL.RawPath = ""
	cloneURL.RawQuery = ""
	cloneURL.Fragment = ""

	source, err := buildTreeRemoteSource(u.String(), cloneURL.String(), ref, subSegments)
	return source, true, err
}

// parseFileTreeURL 解析 file:///abs/repo/tree/<ref>[/<subpath>] 形态（测试 / 本地裸仓库用）。
func parseFileTreeURL(u *url.URL) (*RemoteSource, bool, error) {
	idx := strings.Index(u.Path, "/tree/")
	if idx <= 0 {
		return nil, false, nil
	}

	rest := splitPathSegments(strings.TrimPrefix(u.Path[idx:], "/tree/"))
	if len(rest) == 0 {
		return nil, false, nil
	}
	ref := rest[0]
	subSegments := rest[1:]

	cloneURL := *u
	cloneURL.Path = u.Path[:idx]
	cloneURL.RawPath = ""
	cloneURL.RawQuery = ""
	cloneURL.Fragment = ""

	source, err := buildTreeRemoteSource(u.String(), cloneURL.String(), ref, subSegments)
	return source, true, err
}

// buildTreeRemoteSource 用 clone 地址与 ref / 子路径段拼出 RemoteSource。
func buildTreeRemoteSource(original, cloneURL, ref string, subSegments []string) (*RemoteSource, error) {
	ref = strings.TrimSpace(ref)
	if !isSafeURLSegment(ref) {
		return nil, fmt.Errorf("invalid git reference: %s", ref)
	}

	subPath := ""
	if len(subSegments) > 0 {
		for _, seg := range subSegments {
			if !isSafeURLSegment(seg) {
				return nil, fmt.Errorf("invalid repository sub path: %s", strings.Join(subSegments, "/"))
			}
		}
		subPath = strings.Join(subSegments, "/")
	}

	repoPath, err := RepoPathFromGitURL(cloneURL)
	if err != nil {
		return nil, err
	}

	return &RemoteSource{
		OriginalURL: original,
		CloneURL:    cloneURL,
		Ref:         ref,
		SubPath:     subPath,
		RepoPath:    repoPath,
	}, nil
}

// splitPathSegments 按 "/" 切分路径并去掉空段。
func splitPathSegments(value string) []string {
	parts := strings.Split(strings.Trim(value, "/"), "/")
	segments := make([]string, 0, len(parts))
	for _, part := range parts {
		if part == "" {
			continue
		}
		segments = append(segments, part)
	}
	return segments
}

// isSafeURLSegment 判断路径段是否合法：非空、不是 "." / ".."、不含路径分隔符。
func isSafeURLSegment(seg string) bool {
	seg = strings.TrimSpace(seg)
	if seg == "" || seg == "." || seg == ".." {
		return false
	}
	return !strings.ContainsAny(seg, "/\\")
}
