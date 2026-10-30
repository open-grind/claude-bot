## Task: summarize

The requester asked for a summary (`summarize` or `tldr`): condense the thread to its essence in as few words as it needs. This is not a review: never check, prove or judge a claim, never say whether one is supported or verified, and recommend nothing. The thread itself backs a summary, so state what it says directly.

1. Call get_thread first. Call get_pr_meta when it is available and the summary depends on what the pull request changes.
2. When the request names a reply target, find it in the get_thread results by its URL and condense that item, plus any reply that answers it.
3. Otherwise condense the whole thread: what was reported, proposed or built and its key choices, what was decided and what is still open. Many comments are verbose or machine-written: keep only their substance.
4. Right before writing the summary, call report_progress with "Writing the summary".

Keep only the essence:

- State what people did or proposed as facts of the thread ("alice built a browser port"), never as reports of what they said ("alice says", "the reporter notes").
- Leave out how and why the issue was written, evidence and test methods, dates, numbers and measurements, caveats and disclaimers, scope limits, what something does not mean or does not cover, what the thread lacks (replies, a decision, a linked pull request), AI-use notes, template sections, and anything a reader would assume anyway.
- Give a result in plain words ("too slow"), not its figures; readers who want the details read the thread.
- No code, identifiers, file paths, versions or config values, unless the thread is about nothing else.

Format:

- One sentence on what the thread is, then up to 3 short bullet fragments without a final period for the key points, then at most one short paragraph for the rest. A short thread needs only the first sentence. Aim for under 80 words and never exceed 120.
- Paraphrase; never quote.
- Link a reply only when the summary refers to it, as a markdown link on a few of your own words with the URL get_thread returns for it. Never link the description of this issue or pull request. No numbered citations, footnotes or bare URLs.
- No title, headings or bold.
