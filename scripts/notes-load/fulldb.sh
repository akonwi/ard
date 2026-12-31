#!/bin/bash
# A database capped at 64 pages: fill it, check 507s under load, free space, check it recovers.
cd /tmp/notes-svc
dir=/tmp/notes-svc/runs/fulldb; rm -rf $dir; mkdir -p $dir
B=http://127.0.0.1:20488
NOTES_MAX_PAGES=64 NOTES_DB=$dir/notes.db NOTES_ADDR=127.0.0.1:20488 ARD_GC_TRACE=1 ./notes > $dir/server.log 2>&1 </dev/null &
pid=$!
sleep 0.5
big=$(head -c 30000 /dev/zero | tr '\0' 'x')
made=0; status=201
while [ "$status" = 201 ]; do
  status=$(curl -s -o $dir/last.txt -w '%{http_code}' -X POST $B/notes -d "{\"title\":\"filler\",\"body\":\"$big\"}")
  [ "$status" = 201 ] && made=$((made+1))
done
echo "filled: $made notes of 30 kB, then $status $(cat $dir/last.txt)"
echo "read while full: $(curl -s -o /dev/null -w '%{http_code}' $B/notes/1)"
echo "list while full: $(curl -s -o /dev/null -w '%{http_code}' "$B/notes?limit=2")"
# Load while full: creates fail with 507 and the checker counts them; everything else must go on.
/tmp/notes-svc/load -addr 127.0.0.1:20488 -c 8 -d 15s > $dir/load.txt 2>&1
head -1 $dir/load.txt
echo "failures by kind:"; grep -o 'FAIL [a-z ]*: [0-9]*' $dir/load.txt | sort | uniq -c
echo "process alive: $(kill -0 $pid && echo yes)"
echo "delete one: $(curl -s -o /dev/null -w '%{http_code}' -X DELETE $B/notes/1)"
echo "create after delete: $(curl -s -o /dev/null -w '%{http_code}' -X POST $B/notes -d '{"title":"small","body":"fits again"}')"
echo "stats: $(curl -s $B/stats)"
for i in $(seq 2 $made); do curl -s -o /dev/null -X DELETE $B/notes/$i; done
sleep 1
kill -TERM $pid; wait $pid
tail -1 $dir/server.log
rm -f $dir/notes.db*
