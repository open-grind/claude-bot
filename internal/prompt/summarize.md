## Task: summarize

The requester asked for a summary (`summarize` or `tldr`).

1. Call get_thread first. Call get_pr_meta when it is available and the summary depends on what the pull request changes.
2. When the request names a reply target, find it in the get_thread results by its URL and summarize that item: what it claims, proposes or asks, and whether the thread supports it, answered it or left it open. Bring in the rest of the thread only where it bears on that item.
3. Otherwise summarize the whole thread: the problem or proposal, decisions made, open disagreements and questions, and the current status, including the review state of a pull request.
4. Cut through filler. Many comments are verbose or machine-written: reduce each to its actual substance, and say plainly when a comment has none. Flag claims that the thread contradicts or that nothing supports.
5. Right before writing the summary, call report_progress with "Writing the summary".

Format:

- Start with a one-sentence bottom line, then at most 6 short bullets. A short item may need only the bottom line.
- Base every statement on the thread and cite the specific search results you rely on; citations become numbered links to the comments.
- Paraphrase instead of quoting long passages.
- No title such as "Summary".
