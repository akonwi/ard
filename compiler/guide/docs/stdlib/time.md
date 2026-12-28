---
title: ard/time
description: Lengths of time, the clock, and waiting, on the native target.
---

`ard/time` is part of the [native target](/advanced/native-target/).

## Lengths of time

A length of time is an `Int` that counts nanoseconds. The module has the
units to build one from: `nanosecond`, `microsecond`, `millisecond`,
`second`, `minute` and `hour`.

```ard
use ard/time

fn main() {
  let patience = 90 * time::second
  time::sleep(50 * time::millisecond)
}
```

## The clock

### `now() Time`

The time it is.

### `since(start: Time) Int`

How long ago `start` was.

### `Time`

- `unix() Int`, `unix_milli() Int` and `unix_nano() Int` are the seconds,
  milliseconds and nanoseconds since the start of 1970 in UTC.
- `add(duration: Int) Time` is the time that is `duration` later, or earlier
  if it is negative.
- `sub(earlier: Time) Int` is how long after `earlier` this time is.
- `before(other: Time) Bool` and `after(other: Time) Bool` compare two times.

Differences between times are taken on a clock that only moves forward, so
they are right even when the system's clock was set in between. A time that
did not come from `now`, such as when a file was last changed, has no reading
on that clock (its `elapsed` is empty), and differences with it are taken on
the system's clock.

```ard
use ard/io
use ard/time

fn main() {
  let start = time::now()
  time::sleep(20 * time::millisecond)
  io::print("slept for {time::since(start) / time::millisecond} ms")
}
```

## Waiting

### `sleep(duration: Int)`

Waits for `duration`. Only the calling fiber waits.

### `after(duration: Int) Chan<Time>`

A channel that is sent the time once `duration` has passed. It is for giving
a `select` a way out:

```ard
use ard/io
use ard/time

fn main() {
  let answers = Chan::new<Str>(1)
  select {
    let answer = answers.recv() => io::print(answer.or("closed")),
    time::after(100 * time::millisecond).recv() => io::print("no answer in time"),
  }
}
```
