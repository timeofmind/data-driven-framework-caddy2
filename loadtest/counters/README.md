# Counters: a load test of saves through five nodes

A small app (one class of counters, one account to write them with) run as five
nodes of one cluster on this machine, and a load generator that does what a
browser does — read a record, change it, save it with `If-Match` — through all
five at once.

It looks for the two ways concurrent saves through several nodes can go wrong:

- **a lost save**: two clients read 4, each sends 5, and both are told it was
  saved. The counter ends below the number of saves answered as saved.
- **a save counted twice**: the counter ends above it.

Each worker adds one to a counter: `GET` it on a node, `PUT` the value plus one
with the version it read. A refusal (409, changed by someone else) is made again
from a fresh read on the next node. Fifteen workers add to six counters, and
three more each add to their own slot (`a`, `b`, `c`) of the first counter, so
changes to different slots of one record are made at once too. At the end of a
round every counter must be the number of additions answered as saved, read on
every node; and the values those additions wrote must be 1..n, each once — two
that wrote the same value name the lost one, with the node, the versions and the
time of each.

## Running it

    ./nodes.sh build      # the handler from this checkout, and the generator
    ./nodes.sh fresh      # five nodes on empty data, one account signed up
    ./nodes.sh load -rounds 50
    ./nodes.sh stop

To build against a framework checkout, name a workspace file: `GOWORK=/path/go.work
./nodes.sh build`. The nodes listen on 127.0.0.1:19101-19105; what they hold is
under `work/` (ignored by git): logs in `work/logs`, every save the generator
made in `work/ops.jsonl`.

A round is 720 additions and takes five to fifteen seconds, by the disk under `work/`. It stops at the first
round that is wrong and exits 1. The failures this was written to find were
rare ones — once in tens of thousands of saves — so a pass is many rounds:
100 is 72,000 additions.

All five nodes share one SQLite file, which takes one writer at a time: this
measures correctness under contention, not speed.
