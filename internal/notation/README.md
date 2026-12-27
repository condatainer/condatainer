# internal/notation

Reads the `#KEY: value options ## comment` header lines of recipes, run scripts and helper scripts, and decodes each line into a struct.

## Decisions

- It imports only `utils` and `lifecycle`, so every reader package can import it.
  - Only the header block declares: the leading blank and comment lines, up to the first line of code.
  - `HeaderEnd` is the one place the boundary is decided, and the scheduler packages read their directives with it.
  - The shebang check is here too, since the shebang is the first comment of the block and every script is checked the same way.
- A reader declares the headers it reads as structs, with tags naming the options. The struct is the one list of what a header accepts.
- A reader declares its whole header block as one struct too, a field for each key it reads. `DecodeHeader` fills it, so that struct is the one list of what a file reads.
  - A key with no field is refused, so a typo is never skipped silently. A reader that only warns of such a key, as the helper reader does, names it to pass over.
  - The refusal names the kind of file and the client's release, since the key may belong to another kind or a newer client.
  - It lists no accepted headers. The list is too long for the line of each problem.
  - A field that is not a slice takes one line, so a second `#DESC:` is refused instead of losing one of the two.
  - Every problem in the block is reported at once, so an author fixes a file in one pass.
  - The struct is built from parts: a struct embedded by value with no key tag adds its keys. Each package owns the part for its headers, and one decode reads the whole block.
  - The file stays flat. Parts only group the Go fields, so two parts may hold fields of one name, but never one key.
  - A part embeds no part. One level is all the readers need, and a key is always found in its part or the struct.
  - An option the struct does not name is refused. An option is never dropped silently, since a client that dropped one would build or run something other than the file says.
  - A part tagged `notation:"ignore"` holds headers that only another program reads, such as one that rewrites the file.
  - Its lines are accepted and nothing is decoded, so a mistake in one never stops a build or a run.
  - Its keys are known, so one below the header block is reported.
  - They are in no released name or minimum, since they change nothing a client does.
  - `Describe` of the reading struct leaves them out. A reference lists them by describing the part itself.
- A value type parses its own grammar, with its default unit and range. The decoder knows strings, booleans, whole numbers, lists and `UnmarshalText`, and nothing about memory, time or overlays.
  - A header field may be such a type too, read from the whole value, as a text header is.
- `#MIN_VERSION:` is read before anything else, and a file for a newer client reports only that.
  - Its other problems are likely the newer notation, so listing them would mislead.
  - Each reader still has a field for it, so a second line is refused and one below the header block is reported.
- `Flag` is a header that is on when its line is present, written bare or as `true`, and off when it is written as `false`. Any other value is refused.
- A struct the tags cannot describe panics the first time it is decoded. It is a mistake in the code, and any test that reads the header finds it.
- A header has one of two shapes, and a struct declares which.
  - A text header is kept as written, quotes included, so a shell command in `#TEST:` keeps its quoting.
  - A declaration is a first word and `name=value` options.
- A quote opens a span right after the first `=` of a word, or after a comma that follows it. Prose such as `Anthropic's` in a `#DESC:` stays text, and an unclosed quote there is not an error.
  - Single and double quotes mean the same, so either can hold the other. Nothing expands in one, unlike in a shell, and a backslash is text.
  - The quote that opened a span is written twice to stand inside it.
  - A double quote that was read as part of a value is easy to write by habit and hard to see, so it is not text there.
  - A quote wraps a whole value or one entry of a list, so a comma inside it is text.
  - An option that takes one value takes one span around all of it. Part of a value in quotes is refused.
  - A list type reads its entries already split, since the joined text could not say which comma was quoted.
  - The `##` note and the words follow one rule for quoted spans, so the two cannot disagree.
  - A `.env` line, `NAME=value ## note`, reads its value by the same span rule, through `Assignment`. An unquoted value takes blanks and ends at the first `##`, since a file of variables has no words.
  - `FormatAssignment` writes the line back, quoting a value only where `Assignment` would read it differently.
- A list keeps the order written and is never sorted.
  - `sort=up` or `sort=down` declares the order a value list keeps. Reading never checks it, since order changes nothing that is built or resolved, and lint does.
- A range in a value list is `first..last`. A version holds `-`, as `2024-10` does, and never `..`, so the two cannot be confused.
  - It counts whole numbers only. What lies between two dotted versions depends on what was published.
  - A list holds at most 1,000 values, so a typo such as `1..999999999` is refused. Lists multiply in a template, so the limit is kept low.
- A continued line puts a blank where it breaks, unless one is there or the break follows a comma or `=`. Joining with nothing would glue two words that were only wrapped.
- Nothing wraps after `##`, since the backslash is part of the note. `source lint` warns when a comment line below is then not read.
  - So a word cannot be split across lines.
- Scanning never fails. A broken line continuation is reported by the reader that reads that header.
- An error names the key and the line, and the message can be had without them, for a caller that reports the position its own way.
- The problems of a file print as one headline and a `file:line: #KEY: problem` line each, sorted by line.
  - Each line stands alone, and an editor opens it.
  - Only the headline carries the program's marker.
- The category of a problem is matched with `errors.Is` and never printed, since it says nothing the problem does not.
- A struct's additions, renames, deprecations and retirements are one `Changes` table beside it, declared with `Declare[T]`. The tags say what is read now, and the table says when it came and what was read before.
  - No tag records a release. A value, an old spelling and a retired name have no field to carry one.
  - A name or a value has one entry, so its releases are checked together.
  - A retirement follows a deprecation, so `RetiredIn` needs `DeprecatedIn`.
  - A client at or past `RetiredIn` refuses by itself, and one below it warns. Nothing is edited when the release comes.
  - The client's label and build suffix are dropped for that, so a release candidate shows what the release will refuse.
  - The new spelling of a rename has no entry. It came in the release that deprecated the old one.
  - Each kind's `#DEP:` struct has its own table. A change to one kind never reaches another.
  - A rename of an option that several kinds read is made in all of them, so a shared word keeps one meaning. A deprecation or a retirement may be one kind's own.
  - A table is a package variable in the package of its struct, in any file. One declared after its struct was examined panics.
  - So a reader examines no struct at start. A list it needs from one is worked out at its first read.
  - A table's names are checked when its struct is first decoded, since only then are the live names known.
  - A prefix of options, such as `slot.`, takes only an addition, since a line writes the whole name.
  - A text header takes value entries too, since a choice such as one of `#TYPE:` is its whole value.
  - A header's value is matched without case, since a reader takes such a choice in any case. An option's value is matched as written.
- `OldSpellings` reads a header block against the tables, apart from decoding. A decoder stops at the first retired name of a line, and a rewrite needs every one.
  - `Rename` replaces only the old spelling, so the layout, the quotes and the note of a line stay as the author wrote them.
  - A spelling broken across two lines is left for the author.
- `Apply` changes one word of a declaration and leaves the rest as written, for a program that updates a file.
  - A word broken across lines is written whole on its first line.
- `NewestAddition` reads a header block against the tables, apart from decoding. A reader has no use for the release, and a file's writer does.
  - Where an older client skips an unknown header, a new header counts for nothing, since the file still works without it.
  - A renamed header counts there too. An older client read the old name, so skipping the new one takes away what the file had.
- Decoding returns warnings beside the problems. The decoder prints nothing, and a reader returns its warnings as `Notes`, for its caller to print or to report.
  - A line that has a warning is still read, with the old name read as the new one.
  - A retired name is a problem that matches `ErrRetired`. A reader that skips a retired header takes it out with `SplitRetired`.
  - A retired option or value is not taken out. Skipping it would drop a line the reader does read.
- A released header or option never just disappears. It is read, or it is declared renamed or retired.
  - The released names are listed from the announce or 1.0.0 on, whichever comes first, since a name may change outright before it.
  - A new name joins the list with the change that adds it, so a later removal is caught.
  - A new header or option joins it only once its release is recorded. The minimum of a file is worked out from that, and nothing else would notice a missing one.
  - The values of a closed set are not listed.
- A header and an option are described by a `doc:` tag on their field, so the description is declared with what reads it.
  - A tag cannot hold a backtick, so single quotes mark text a file writes. A description has no apostrophe.
  - A description says what to write, not where the value is shown or stored. Those places cannot all be listed.
- The example files of the reference are in the `examples/` folder of the package that reads them.
  - What run scripts and helpers share is written once, in `runtime/mount`. Their own folders add only the forms that one of them takes.
- A file nobody can edit, such as a recipe inside an image, leaves out what is accepted instead.

## Examples

### A header block

```bash
#!/bin/bash
#DEP: samtools/1 min=1.10
#PARAM: auth default=github values=github,microsoft desc='Authentication provider' ## shown in the form
#MEM: 48G slot.genome=grch38
#TEST: samtools --version | grep -q '1.25'
#DESC: Anthropic's agent
#PH: version \
#   values=4.145.2,4.145.0,\
#   4.144.0
echo start
```

- The shebang is a comment, and `echo start` ends the block. A header after it declares nothing.
- `## shown in the form` is for people. No program reads it.
- The three `#PH:` lines are one header, reported at its first line.

### Declarations

A first word, then `name=value` options.

| Line | Read as |
|---|---|
| `#DEP: samtools/1 min=1.10` | `samtools/1`, with `min` = `1.10` |
| `#PARAM: auth default=github values=github,microsoft desc='Authentication provider'` | `auth`, with `default` = `github`, `values` = `github` and `microsoft`, `desc` = `Authentication provider` |
| `#PARAM: x desc='it''s ## not a note'` | `x`, with `desc` = `it's ## not a note` |
| `#PARAM: x values=fast,'very slow'` | `x`, with `values` = `fast` and `very slow` |
| `#MEM: 48G slot.genome=grch38` | `48G`, with the condition `genome` = `grch38` |
| `#ENV: MSG value='hello world'` | `MSG`, with `value` = `hello world` |
| `#PH: v values=50..22` | `v`, with `values` = 50, 49, … 22, never sorted |
| `#PH: v values=50..22 sort=down` | the same list, declared to count down |

### Text headers

The whole value, as written.

| Line | Read as |
|---|---|
| `#TEST: samtools --version \| grep -q '1.25'` | the command, quotes kept |
| `#DESC: Anthropic's agent ## for people` | `Anthropic's agent`: a quote after no `=` is text |
| `#TEST: env X='##' true` | `env X='##' true`: a `##` in quotes is not a note |

### Refused

Each refusal names the key and the line.

| Line | Refused because |
|---|---|
| `#DEP: samtools bogus=1` | The header takes no such option. The refusal lists the options it takes. |
| `#DEP: samtools min=1.10 min=1.12` | An option is written twice. |
| `#DEP: samtools min=` | An option has no value. |
| `#DEP: samtools min=1.10 extra` | A plain word follows an option. |
| `#DEP: samtools optional=yes` | The value does not fit its option: a boolean is `true` or `false`. |
| `#PARAM: auth desc='never closed` | A quote never closes. |
| `#PARAM: x values=a, b` | A list has a blank after a comma. |
| `#SLOT: genome choices=a,*,b` | A list has `*` before its end. |
| `#DEP: samtools \` then `echo hi` | A continued line does not continue onto a comment line. |
