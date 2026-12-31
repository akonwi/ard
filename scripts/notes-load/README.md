# notes-load

The load generator and scripts behind
[examples/notes-service/LOAD.md](../../examples/notes-service/LOAD.md). Each
worker runs one note's life over and over (create, read twice, update, read,
list by id or by its own tag, delete, read the 404) and checks every status
and body. `-abusers` adds workers that send malformed requests and hang up
mid-request.

```sh
mkdir -p /tmp/notes-svc
go build -o /tmp/notes-svc/load .
./run.sh /tmp/notes-svc/notes label 20484 -c 64 -d 60s     # THREADS=1, FDS=256, SETTLE=1 optional
./fulldb.sh                                                 # expects the server at /tmp/notes-svc/notes
```
