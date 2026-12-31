#!/bin/bash
# run.sh <binary> <label> <port> [load flags...]
# Starts the server on a fresh database, samples its RSS every second while
# the load runs, stops it with SIGTERM and prints what it reported.
set -u
ulimit -n 4096
bin=$1; label=$2; port=$3; shift 3
dir=/tmp/notes-svc/runs/$label
rm -rf "$dir"; mkdir -p "$dir"
# FDS limits the server's descriptors alone; the load generator keeps 4096.
env ${THREADS:+ARD_THREADS=$THREADS} NOTES_DB=$dir/notes.db NOTES_ADDR=127.0.0.1:$port ARD_GC_TRACE=1 sh -c "ulimit -n ${FDS:-4096} && exec \"\$0\"" "$bin" > "$dir/server.log" 2>&1 </dev/null &
pid=$!
sleep 0.5
( while kill -0 $pid 2>/dev/null; do ps -o rss= -p $pid >> "$dir/rss.txt"; sleep 1; done ) </dev/null >/dev/null 2>&1 &
sampler=$!
/tmp/notes-svc/load -addr 127.0.0.1:$port "$@" > "$dir/load.txt" 2> "$dir/progress.txt"
status=$?
sleep ${SETTLE:-0}; curl -s --max-time 5 http://127.0.0.1:$port/stats > "$dir/stats.txt"; kill -TERM $pid; wait $pid; kill $sampler 2>/dev/null; wait $sampler 2>/dev/null
n=$(wc -l < "$dir/rss.txt")
warm=$(( n / 5 ))
rss=$(tail -n +$((warm+1)) "$dir/rss.txt" | sort -n | awk 'NR==1{min=$1} {max=$1} END{print "rss_after_warmup_kb=" min "-" max}')
peak=$(sort -n "$dir/rss.txt" | tail -1)
echo "$label load_exit=$status $(head -1 "$dir/load.txt") $rss peak_kb=$peak samples=$n $(grep 'objects live' "$dir/server.log") $(grep -o '"cached":[0-9]*' "$dir/stats.txt")"
tail -n +2 "$dir/load.txt"
rm -f "$dir"/notes.db*
