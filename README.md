# Plakar integrations

This repository holds all the official Plakar integrations.

Community-maintained integrations don't need to live in this
repository, you're free to host them on any git repository
(does not even need to be GitHub!) and open a pull request
on [hub.git](https://github.com/PlakarKorp/hub.git) with the
recipe for inclusion.

## Contributing

PRs are welcome!  Each integration has its own branch, so for e.g. if
you want to submit a change for the s3 integration:

	$ git clone -b integration/s3 ssh://git@github.com/PlakarKorp/integrations.git

Don't forget to pick the right base branch when opening a PR!  (in
this case, `integration/s3`.)


## Advanced: working on multiple integrations

If you need to work concurrently on multiple integrations, `git
switch` all the time can become annoying.  Worktrees could be an
answer though.

	$ git clone ssh://git@github.com/PlakarKorp/integrations.git
	$ cd integrations
	$ git worktree add ../s3  integration/s3
	$ git worktree add ../k8s integration/k8s

Then, you should be able to find the s3 code in `../s3/s3`, and
similarly the kubernetes one in `../k8s/k8s`.  Unfortunately git does
not allow to strip components off the front of the path, so the
"double integration name" is not remove-able.

If using [got](https://gameoftrees.org) instead:

	$ cd /git
	$ got clone ssh://git@github.com/PlakarKorp/integrations.git
	$ cd ~/w/pk  # workspace for plakar korp
	$ got checkout -b integration/s3  -p s3  /git/integrations.git
	$ got checkout -b integration/k8s -p k8s /git/integrations.git

This should create two checkouts by stripping the leading directory.

## Importing a new integration

Requirements:
1. each integration should live in its own branch which has only the
   history for that integration;
2. each integration should be in a sub-directory, because we merge
   stable releases in main.

The only exception to rule 2 is the `.github` directory that *must*
live at the top-level directory.

Keeping this in mind, to add a new integration "foo":

	$ git worktree add --orphan -b integration/foo ../foo
	$ mkdir ../foo/foo
	$ cd ../foo/foo

make sure there's a "double name" in the path, i.e.

	$ pwd
	.../foo/foo

Because this is important for the requirement 2!  Remember: Only the
`.github` directory can, in case it is used, be at the top-level of your
worktree.

Then, actually write the code for the integration:

	$ go mod init github.com/PlakarKorp/integrations/foo
	$ ed connectors.go
	... write the code
	$ ed manifest.yaml
	... write the manifest
	$ cp ../../integrations/example/Makefile .
	$ ed Makefile
	... edit accordingly to the foo integration
	... usually ,s/example/foo/g should be enough

At this point, you should have a working integration that you can test with:

	$ make package install

At this point, feel free to commit in the `integration/foo` branch.

If using [got](https://gameoftrees.org) the process is similar:

	$ mkdir -p foo/foo
	$ cd foo/foo
	$ go mod init ...
	$ ed connector.go # happy hacking, etc...
	$ cp ../integrations/example/Makefile .
	$ sed -i s/example/foo/g Makefile

Then, import it as a standalone branch:

	$ cd /git/integrations.git
	$ got import -b integration/foo -m 'inital import of foo' /path/to/foo # NOT foo/foo !!

Then, check out a fresh work tree as usual with the -p foo option:

	$ got checkout -b integration/foo -p foo /git/integrations.git 

## Releasing an integration

When you're ready to finally release an integration, be it for the
first time or as an update, the recommended way is the "Release
Integration" GitHub Actions workflow.

First, make sure `VERSION` in the integration's Makefile is bumped and
committed on the `integration/foo` branch.  Then, from the Actions tab
(or with `gh`), run the workflow with:

* `integration`: the integration name, e.g. `foo`;
* `version`: a strict SemVer tag with the `v` prefix, e.g. `v1.1.0`;
* `commit` (optional): the commit to tag, which must be on
  `integration/foo`.  Defaults to the tip of the branch;
* `notes` (optional): release notes, added to the tag message after
  the `Release foo/v1.1.0` line.  Ignored if the tag already exists.

For example:

	$ gh workflow run release.yml -f integration=foo -f version=v1.1.0

The workflow creates and pushes the annotated tag `foo/v1.1.0`, then
opens a `chore(release): foo/v1.1.0` pull request against `main` and
rebase-merges it (as soon as the required checks pass.)  It is safe to
re-run: if the tag already exists on `integration/foo` it's reused,
and if it's already in `main` nothing is done.

Finally, the workflow does not make the GitHub release nor update
[hub.git](https://github.com/PlakarKorp/hub.git), so don't forget to
make a release on github with the changelog and bump the version in
hub.git as well.
