package review

import "testing"

// A push and a write to GitHub are found however the command is written;
// commands that only read are not.
func TestPublishesFindsPushesAndGitHubWrites(t *testing.T) {
	for command, want := range map[string]bool{
		"git push":                     true,
		"git push origin oak/1a2b3c4d": true,
		"GIT_SSH_COMMAND='ssh -i k' git push -u origin HEAD": true,
		"git -C /repo push":                                  true,
		"git -c user.name=a --no-pager push --force":         true,
		"/usr/bin/git push":                                  true,
		"go test ./... && git push":                          true,
		"git add -A && git commit -m x && git push origin x": true,
		"echo y | git push":                                  true,
		"env -i PATH=/usr/bin git push":                      true,
		"timeout 60 git push":                                true,
		"bash -c 'git push origin main'":                     true,
		"eval git push":                                      true,
		"echo $(git push)":                                   true,
		"git $cmd":                                           true,
		"gh pr create --fill":                                true,
		"gh pr merge 12 --squash":                            true,
		"gh pr comment 12 -b ok":                             true,
		"gh -R o/r pr create":                                true,
		"gh pr --repo o/r create":                            true,
		"gh issue create -t bug":                             true,
		"gh release create v1":                               true,
		"gh repo delete o/r --yes":                           true,
		"gh gist create a.txt":                               true,
		"gh workflow run ci.yml":                             true,
		"gh run rerun 1":                                     true,
		"gh secret set TOKEN":                                true,
		"gh variable set X":                                  true,
		"gh api -X POST repos/o/r/issues":                    true,
		"gh api --method=PATCH repos/o/r":                    true,
		"gh api repos/o/r/issues -f title=x":                 true,
		"gh api repos/o/r/labels --input labels.json":        true,
		"git status":                                         false,
		"git log --oneline -5":                               false,
		"git -C /repo diff":                                  false,
		"git commit -m 'push it later'":                      false,
		"echo git push":                                      false,
		"gh pr view 12":                                      false,
		"gh pr list":                                         false,
		"gh pr checks":                                       false,
		"gh pr checkout 12":                                  false,
		"gh issue view 3":                                    false,
		"gh repo clone o/r":                                  false,
		"gh run watch":                                       false,
		"gh api repos/o/r/pulls":                             false,
		"gh api -X GET repos/o/r/pulls -f state=open":        false,
		"gh auth status":                                     false,
		"gh pr":                                              false,
		"ls ~/.gitconfig":                                    false,
	} {
		if got := Publishes(command); got != want {
			t.Errorf("Publishes(%q) = %v, want %v", command, got, want)
		}
	}
}
