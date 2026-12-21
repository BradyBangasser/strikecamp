// Package wip holds the script that saves uncommitted work on exit.
package wip

// Script runs inside the project container (the project's own git, in its
// own sandbox) with $WIP_BRANCH set. It commits the whole working tree,
// untracked files included and ignored files excluded, on top of HEAD as
// refs/heads/$WIP_BRANCH. Any earlier WIP tip that HEAD doesn't already
// contain becomes a second parent, so pushing it is always a fast-forward and
// never loses old WIP. It then moves HEAD to the WIP branch and resets the
// index, so the working tree matches HEAD exactly and done's checks (which
// don't trust this script) can verify it.
const Script = `
set -eu
cd /work/repo
idx=/tmp/camp-wip-index
rm -f "$idx"
head=$(git rev-parse --verify -q HEAD || true)
parents=""
if [ -n "$head" ]; then
  GIT_INDEX_FILE=$idx git read-tree "$head"
  parents="-p $head"
fi
for ref in "refs/heads/$WIP_BRANCH" "refs/remotes/origin/$WIP_BRANCH"; do
  old=$(git rev-parse --verify -q "$ref^{commit}" || true)
  [ -n "$old" ] || continue
  case " $parents " in *" $old "*) continue;; esac
  if [ -n "$head" ] && git merge-base --is-ancestor "$old" "$head"; then continue; fi
  parents="$parents -p $old"
done
GIT_INDEX_FILE=$idx git add -A
tree=$(GIT_INDEX_FILE=$idx git write-tree)
git config user.name >/dev/null || export GIT_AUTHOR_NAME=strikecamp GIT_COMMITTER_NAME=strikecamp
git config user.email >/dev/null || export GIT_AUTHOR_EMAIL=strikecamp@localhost GIT_COMMITTER_EMAIL=strikecamp@localhost
commit=$(git commit-tree "$tree" $parents -m "WIP saved by camp on exit")
git update-ref "refs/heads/$WIP_BRANCH" "$commit"
git symbolic-ref HEAD "refs/heads/$WIP_BRANCH"
git reset -q
rm -f "$idx"
echo "$commit"
`
