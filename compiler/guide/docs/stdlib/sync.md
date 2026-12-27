---
title: ard/sync
description: A mutex, for a value that fibers share.
---

`ard/sync` is the same on every target.

## Mutex

A `Mutex` holds a value that one fiber at a time may use. The value is inside
the mutex, and the only ways to it take a turn: it cannot be read or changed
without waiting for whoever has it.

```ard
use ard/async
use ard/sync

let count = sync::Mutex::new(0)

async::start(fn() {
  count.with(fn(n: &mut Int) {
    n.* = n.* + 1
  })
})

let now = count.get()
```

| | |
|---|---|
| `sync::Mutex::new(value)` | a mutex around a value, which is the mutex's from then on |
| `mutex.with(fn(value: &mut T) { ... })` | runs the function with the value, which it may change |
| `mutex.get()` | a copy of the value as it is now |
| `mutex.set(value)` | replaces the value |

A mutex is shared by copying it, as a channel is: every copy is the same
mutex. A function given to a fiber captures one like any other value.

### What `with` gives back

`with` returns nothing. To take something out of the value, read it with
`get`, or change a binding the function captured:

```ard
let total = &mut 0
ledger.with(fn(entries: &mut [Int]) {
  for entry in entries.* {
    total.* = total.* + entry
  }
})
```

### One turn at a time

The function given to `with` must not use the same mutex. It is holding the
value the second use would wait for, so it would wait for good. A program
with every fiber waiting ends, saying that all of them are asleep.

### With the collector off

A mutex owns its value. `Mutex::new` takes the value, `get` gives a copy, and
`set` takes the new value and frees the old.
