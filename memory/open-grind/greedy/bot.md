# greedy

- Run greedy as a stateless Matrix appservice over plain HTTP (axum, reqwest, serde structs); don't add matrix-sdk.
- Don't reintroduce rules verification over DM; it added too much friction.
- Keep `calibration.yaml` compiled into the binary, deployment settings in `config.yaml` and `faq.json` (passed by `--config` and `--faq`), and only HOST, PORT and the two tokens in the environment.
- Allow clap `///` doc comments, which become `--help`; no other comments. State facts about external systems through named helpers, constants and test names.
- Fix FAQ misses with paraphrases in `faq.json`; never add a "did you mean" list or log question text.

## Answering

- Answer unprompted only for a '?' plus a score above the high threshold, or the stricter short-question threshold for 2-3 words; dropping the '?' doubled volume and wrong answers.
- Between the low and high thresholds, offer with a 🙋 reaction; a click answers once.
- A ping answers the text after it; in a reply it answers the pinger's text, and only a bare ping falls back to the replied-to message. A bare ping without a reply gets "How may I help?".
- Pings use `mention_threshold` alone (at or below `low_threshold`), never the short-question threshold.
- Never trigger on the bot's own messages, except replies to its numbered list or its "How may I help?" prompt.
- Close top scores produce a numbered list with keycap reactions; a number reply or the first click of a digit answers, anything else gets "Pick the question number in my message".
- Lists, prompts and offers expire after 50 room messages or 24 hours; there is no answer cooldown.
