package utils

import "testing"

func TestParseRemoteSourceURL(t *testing.T) {
	cases := []struct {
		name      string
		rawURL    string
		wantClone string
		wantRef   string
		wantSub   string
		wantRepo  string
		wantTree  bool
		wantErr   bool
	}{
		{
			name:      "github tree with sub path",
			rawURL:    "https://github.com/biox-dev/genome-qc-annotation-panaroo-iqtree/tree/main/script/276b12f8-ad6e-4590-ad2c-f8abbcbf4045",
			wantClone: "https://github.com/biox-dev/genome-qc-annotation-panaroo-iqtree",
			wantRef:   "main",
			wantSub:   "script/276b12f8-ad6e-4590-ad2c-f8abbcbf4045",
			wantRepo:  "biox-dev/genome-qc-annotation-panaroo-iqtree",
			wantTree:  true,
		},
		{
			name:      "github tree with trailing slash",
			rawURL:    "https://github.com/owner/repo/tree/dev/script/demo/",
			wantClone: "https://github.com/owner/repo",
			wantRef:   "dev",
			wantSub:   "script/demo",
			wantRepo:  "owner/repo",
			wantTree:  true,
		},
		{
			name:      "github tree root",
			rawURL:    "https://github.com/owner/repo/tree/main",
			wantClone: "https://github.com/owner/repo",
			wantRef:   "main",
			wantSub:   "",
			wantRepo:  "owner/repo",
			wantTree:  true,
		},
		{
			name:      "gitee tree keeps embedded credentials",
			rawURL:    "https://user:token@gitee.com/owner/repo/tree/main/script/demo",
			wantClone: "https://user:token@gitee.com/owner/repo",
			wantRef:   "main",
			wantSub:   "script/demo",
			wantRepo:  "owner/repo",
			wantTree:  true,
		},
		{
			name:      "gitlab dash tree",
			rawURL:    "https://gitlab.com/owner/repo/-/tree/main/script/demo",
			wantClone: "https://gitlab.com/owner/repo",
			wantRef:   "main",
			wantSub:   "script/demo",
			wantRepo:  "owner/repo",
			wantTree:  true,
		},
		{
			name:      "plain https repo",
			rawURL:    "https://github.com/owner/repo.git",
			wantClone: "https://github.com/owner/repo.git",
			wantRepo:  "owner/repo",
			wantTree:  false,
		},
		{
			name:      "ssh repo",
			rawURL:    "git@github.com:owner/repo.git",
			wantClone: "git@github.com:owner/repo.git",
			wantRepo:  "owner/repo",
			wantTree:  false,
		},
		{
			name:      "file tree",
			rawURL:    "file:///tmp/upstream/tree/main/script/demo",
			wantClone: "file:///tmp/upstream",
			wantRef:   "main",
			wantSub:   "script/demo",
			wantRepo:  "tmp/upstream",
			wantTree:  true,
		},
		{
			name:    "rejects traversal sub path",
			rawURL:  "https://github.com/owner/repo/tree/main/script/../secret",
			wantErr: true,
		},
		{
			name:    "rejects empty url",
			rawURL:  "   ",
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			source, err := ParseRemoteSourceURL(tc.rawURL)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("ParseRemoteSourceURL(%q) should fail, got %+v", tc.rawURL, source)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseRemoteSourceURL(%q): %v", tc.rawURL, err)
			}
			if source.CloneURL != tc.wantClone || source.Ref != tc.wantRef || source.SubPath != tc.wantSub || source.RepoPath != tc.wantRepo {
				t.Fatalf("source = %+v, want clone=%q ref=%q sub=%q repo=%q", source, tc.wantClone, tc.wantRef, tc.wantSub, tc.wantRepo)
			}
			if source.IsTreeSource() != tc.wantTree {
				t.Fatalf("IsTreeSource = %v, want %v", source.IsTreeSource(), tc.wantTree)
			}
		})
	}
}
