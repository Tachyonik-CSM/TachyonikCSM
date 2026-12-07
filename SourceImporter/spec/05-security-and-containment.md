# SourceImporter — 5. Security and containment

Status: **Accepted** · Area code: `SEC`

How SourceImporter authenticates, whose data reaches whom, what reaches the
AI and the log, and how routine code — written by a model, run over files
anybody may upload — is kept in bounds.

## 1. Authentication

**SI-SEC-01** Every call SourceImporter makes to a platform service, and every
WebSocket connection it opens, MUST carry that service's internal service key.
*Reason: the internal endpoints serve and accept any user's data for whoever
holds the key. They are refused without it. As SA-SEC-01.*

**SI-SEC-02** The service keys and the AI's API keys MUST NOT be logged, nor be
put into a routine or the context a routine is given.
*Reason: the log is read in support cases and shipped to log collectors; a key
in it is a key handed out. As SA-SEC-02.*

## 2. Whose data goes where

**SI-SEC-03** Every record SourceImporter creates MUST be created for the owner
of the source it was read from, and linked to that source; its outcome MUST be
written to that source only, and its audit event sent to that source's owner
only (SI-IMP-19).
*Reason: SourceImporter reads every user's sources (SI-IMP-01) and writes into
every user's assets with a key AssetManager trusts to name the owner
(AM-SEC-13). A record or an event on the wrong owner would show one user's
systems and weaknesses to another.*

**SI-SEC-04** A routine MUST be given only the import context of the source it
reads (SI-IF-03): no owner, no other source, no other user's records.
*Reason: what a file contains does not depend on whose it is. A routine that
could see the owner could treat users differently, or put one user's data into
what it returns for another.*

**SI-SEC-05** SourceImporter MUST NOT send a source's content, or anything from
it, outside the platform.
*Reason: a scan report describes an organisation's systems and weaknesses.*

## 3. What reaches the AI and the log

**SI-SEC-06** What SourceImporter sends to an AI MUST be limited to the system
prompt, with the record schemas filled in, and the rule (SI-GEN-08). No
source, no content, no file name and no user MUST be sent.
*Reason: the AI may be an external provider. A rule is an administrator's text
about a format in general, and the schemas are AssetManager's published
document; a source is one organisation's data. As SA-SEC-06.*

**SI-SEC-07** A source's content MUST NOT be logged. Of what a routine read
from it, only the names of records AssetManager refused and the fields of
records that do not fit the schemas (SI-IMP-12) MAY be logged.
*Reason: the log at INFO and above goes to production log collectors. The
refused names and misfit fields are what an operator needs to see why an
import fell short; the rest of the file is not.*

## 4. Containing generated code

Routine code is written by a model from a prompt, and an administrator's
wording can steer it. The file it reads was uploaded by any user, and may be
made to trip it. Both are treated as untrusted on every path.

**SI-SEC-08** Every call into a routine — running its top-level code, the call
of `importFunction()`, and reading what it returns — MUST run within an
execution budget per call (SI-OPS-15, 30 seconds by default) and be
interrupted when it overruns.
The interruption MUST fail that source (or that mock context) only, and MUST
NOT stop the daemon.
*Reason: the engine cannot be preempted, and SourceImporter imports one source
at a time. A runaway loop or a catastrophic regular expression — which a
crafted file can trigger — would stop every import until a restart. Reading
the returned object runs getters and `toString` the routine defines, so it
needs the budget too. As SA-SEC-08.*

**SI-SEC-09** The call stack of a routine MUST be bounded, so that runaway
recursion fails as an error.
*Reason: the budget stops a loop; recursion exhausts the stack, faster than
the timer fires, and a Go stack overflow cannot be recovered. As SA-SEC-09.*

**SI-SEC-10** Every import of a source, every test, and every mock context of a
validation, MUST run the routine in a fresh JavaScript engine.
*Reason: one rule's routine reads every user's files of its type. A global a
routine sets while reading one user's file must not reach the next file,
another user's included. As SA-SEC-10.*

**SI-SEC-11** A routine MUST be given nothing but its import context: no access
to the network, files, processes, or functions of the daemon, beyond the
read-only parsed views of SI-IF-04. Stored routine code MUST match its
recorded checksum before it runs — the active routine (SI-GEN-16) and a test
routine (SI-IMP-15) alike.
*Reason: a routine needs to read, not to act; whatever is not handed in cannot
be misused. Its records reach AssetManager only through SourceImporter, which
sets the owner and the source itself. Code changed in the database after it
was validated must not run.*

**SI-SEC-12** What a source costs before a routine runs MUST be bounded: the
file read at most to 16 MiB (SI-IMP-09), and the extraction of a PDF's text
bounded in the input it parses and the text it produces, a fault in the
parser failing that source only.
*Reason: parsing happens in Go, outside the routine's budget, and builds a
document many times the file's size (about 48 times for XML, 20 times for
JSON). The file is the only thing between an upload and the heap it becomes.
The PDF parser is a library that panics on malformed input. As SA-SEC-12.*

## 5. Known deviations

None known.

## 6. Open questions

None open.
