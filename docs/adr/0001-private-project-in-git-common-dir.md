# Keep a private project in the clone's git common directory

A user wants to run assay in a repo without committing anything and without editing the repo's `.gitignore`. That calls for a **private project**, and it lives at `<git-common-dir>/assay/`, which is `.git/assay/` in the main checkout. Assay finds it on its own: it walks up looking for `.assay/` as before, and if there is none, it looks in the git common directory of the repo that holds the working directory. It locates that directory by reading `.git`, `gitdir` and `commondir` itself, without calling git. A repo with both an `.assay/` and a private project is refused, so assay never has to merge two projects.

## Considered options

- **In the working tree, hiding itself** (an `.assay/` whose own `.gitignore` says `*`): this needs no new lookup, but every new `git worktree` starts without the project and `git clean -fdx` deletes it. Agents run in worktrees, so this fails exactly where the project is used most.
- **Under the home directory** (`~/.config/assay/projects/<key>/`): this survives a reclone and can be shared by several clones, but it needs a key. Keying by remote URL breaks when the remote is renamed, and keying by path breaks when the repo moves; either way the project gets orphaned without anyone noticing.
- **In the git common directory** (chosen): every worktree of the clone shares it, git never tracks it, `git clean` doesn't touch it, and no key is needed because it is tied to the clone. The cost is that deleting the clone deletes the project.

## Consequences

- For a private project, the project root is the top of the worktree it was opened from, so the terminal's working directory, `file:` secrets and the recorded git state all describe the worktree under test. Runs from every worktree go to the same `runs/`.
- Provenance records flow and helper paths relative to the project directory (`flows/x.star`), not to the repo root, so evidence doesn't depend on where the project lives.
- Problems cite a file relative to the project root when it is under the root, and by its absolute path otherwise, as for a private project opened from a linked worktree.
- Tools and skills ask `assay dir` for the project directory rather than assuming `.assay/`.
