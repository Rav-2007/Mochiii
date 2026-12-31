# Better search

`mochiii --better-search`, in a project folder, rebuilds that folder's index with
`jina-embeddings-v2-base-code` (Apache-2.0, int8, 768 dimensions), a larger model
trained on code. It is off until you ask for it, and it is a choice per folder,
kept in the folder's index: an index can only be searched with the model that
built it. `mochiii --index` keeps the choice, and `mochiii --standard-search`
goes back.

| | Standard | Better |
|---|---|---|
| Download, once per computer | 33 MB | 157 MB |
| Indexing | -- | three to four times as long |
| Helper's memory | about 110 MB | about 270 MB |

**Is it worth it?** On 120 questions about six open-source projects (Python,
TypeScript, Rust and Java) it put the right code in front of the model for 112,
against 103. On 75 questions about Mochiii's own code, which is mostly Go, it was
no better: 59 against 61. The measurements are in
[RETRIEVAL_EVAL_TREND.md](RETRIEVAL_EVAL_TREND.md). Try it on your project, and go
back if it does not help.

Code search is off in the folder while the new index is built. Stopping halfway
leaves it off until the next `mochiii --index`; nothing else is lost. Both models
run on your computer, and no code leaves it.
