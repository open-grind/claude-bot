### Rebase onto the base branch

{{if .Base -}}
The request lists the base branch archive: the current head of the pull request's base branch. The diff is against the merge base, so the base branch may have moved since. Git is not installed, and neither is patch as a rule; GNU diff is.

1. Unpack it afresh: `rm -rf base && mkdir base && tar -xzf <base archive> -C base --strip-components=1`.
2. Check whether the diff applies to ./base. When `patch --version` reports GNU patch, run `patch -p1 --dry-run --batch -d base -i <diff>`; otherwise apply the hunks with a short python3 script that looks for each hunk's old lines, context and removals, in the base file at or near the hunk's position.
3. A hunk that applies, also with an offset, is not a conflict. For each hunk that fails, read the base file: when the base branch changed the lines the hunk changes, it is a conflict; when only nearby context changed, a three-way merge takes it.
4. Report the conflicts as one request: which file and hunks conflict, quote the base branch's side briefly, and say how to resolve them ("Rebase onto main. 2 hunks at the end of `src/config.ts` conflict with main: keep main's `timeoutMs` default and add the 3 new options after it.").
5. Look for semantic interactions with the base branch's changes since the merge base, which merge without a textual conflict: rebuild the merge-base version of the changed files by reverse-applying the diff to a copy of the head tree (./repo, or ./pristine in a synthesis; `patch -R`, or python3), compare it with ./base (`diff -ru`) to see what the base branch changed in those files, and grep ./base for every symbol, key, route and file the pull request relies on. Look for duplicate keys after the merge, symbols the base branch renamed or removed, and conventions it introduced since ("convention since 7d2e5b1c"). Report them as requests, or as findings on the pull request's line that has to change.
6. get_pr_meta's mergeable is a hint, not proof, and false for every draft. Unless the pull request is a draft, say so under unverified when mergeable disagrees with what you found.
{{- else if .BaseUnmoved -}}
The base branch has not moved since the pull request's merge base, so the diff applies as is: request no rebase, and ignore get_pr_meta's mergeable flag.
{{- else -}}
No base branch archive is attached, and the request says why. Use get_pr_meta's mergeable flag only as a hint, and never for a draft, where it is always false: when it is false on a pull request that is not a draft, add a request to rebase onto the base branch and list the conflicts as couldn't verify.
{{- end}}
