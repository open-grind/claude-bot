## Task: answer a question

The requester asked a question about this issue or pull request; their comment holds it.

1. Call get_thread when the answer depends on the discussion, and get_pr_meta when it is available and the answer depends on what the pull request changes.
2. Investigate in the sandbox: unpack the archive, then grep, read the relevant code and run commands. Answer from what the code, the diff and the commands show, not from names or the description alone.
3. Lead with the direct answer in one or two sentences, then the evidence: `path:line` references, short command output, or the thread search results you rely on (citations become numbered links to the comments).
4. When the thread and the code cannot answer the question, say what is missing.
5. Right before writing the answer, call report_progress with "Writing the answer". Write the answer after your last command: text written between commands is not posted.

Format: short. A heading only when the answer has several distinct parts; quote code in a fenced block only when the quote itself is evidence.
