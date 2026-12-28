---
title: ard/time
description: Lengths of time, the clock, dates, and waiting, on the native target.
---

`ard/time` is part of the [native target](/advanced/native-target/).

## Lengths of time

A length of time is an `Int` that counts nanoseconds. The module has the
units to build one from: `nanosecond`, `microsecond`, `millisecond`,
`second`, `minute`, `hour` and `day`.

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
- `utc() DateTime`, `local() DateTime` and `at_offset(seconds: Int) DateTime`
  are the [date and time of day](#dates) it is in UTC, where the machine
  is, and so many seconds east of UTC.
- `to_str() Str` is the time as text, in UTC: `2026-03-09T14:05:07Z`.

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

## Dates

A `Time` is a point in time, the same everywhere. A `DateTime` is what a
calendar and a clock on the wall show at that time somewhere.

```ard
use ard/io
use ard/time

fn main() {
  let now = time::now()
  io::print(now.to_str())                               // 2026-03-09T14:05:07Z
  io::print(now.local().format("%A %e %B %Y, %H:%M"))   // Monday  9 March 2026, 15:05

  let due = time::date(2026, 12, 24, hour: 18).time()
  io::print("{due.sub(now) / time::day} days to go")
}
```

### `DateTime`

| Field | |
| --- | --- |
| `year: Int` | |
| `month: Int` | 1 for January to 12 for December |
| `day: Int` | The day of the month, from 1 |
| `hour: Int`, `minute: Int`, `second: Int`, `nanosecond: Int` | The time of day, with `hour` from 0 to 23 |
| `offset: Int` | How many seconds east of UTC the clock is |
| `zone: Str` | The zone's short name, `UTC` or `CEST`. Empty when only the offset is known |

- `time() Time` is the time this is. A field may be out of its range and is
  carried over: the 32nd of January is the 1st of February, and month 13 is
  January of the year after. So the same day a month later is the same
  fields with one more in `month`.
- `weekday() Int` is the day of the week, 0 for Sunday to 6 for Saturday.
- `year_day() Int` is the day of the year, 1 for the 1st of January.
- `to_str() Str` is the date as programs write it for one another (RFC
  3339): `2026-03-09T14:05:07Z`, `2026-03-09T15:05:07.25+01:00`. A fraction
  of a second is written only when there is one.
- `format(layout: Str) Str` is the date laid out by `layout`.

### `date(year: Int, month: Int, day_of_month: Int, hour: Int?, minute: Int?, second: Int?) DateTime`

A date in UTC, at midnight unless a time of day is given.

### `parse(text: Str) Time!Str`

Reads a time written the way `to_str` writes one: `2026-03-09T14:05:07Z`,
with a fraction of a second or not, and with `Z` or an offset such as
`+01:00`. A date alone, `2026-03-09`, is midnight in UTC.

### Layouts

In a layout a `%` and a letter stand for a part of the date, and anything
else is written as it is. The letters are those of C's `strftime`.

| | | | |
| --- | --- | --- | --- |
| `%Y` | year, `2026` | `%y` | year, `00` to `99` |
| `%m` | month, `01` to `12` | `%B`, `%b` | `January`, `Jan` |
| `%d` | day, `01` to `31` | `%e` | day, ` 1` to `31` |
| `%A`, `%a` | `Monday`, `Mon` | `%j` | day of the year, `001` to `366` |
| `%H` | hour, `00` to `23` | `%I`, `%p` | hour, `01` to `12`, and `AM` or `PM` |
| `%M` | minute | `%S` | second |
| `%L`, `%f`, `%N` | milliseconds, microseconds, nanoseconds | `%s` | seconds since the start of 1970 |
| `%z`, `%:z` | `+0100`, `+01:00` | `%Z` | the zone's name, or its offset when it has none |
| `%F` | `%Y-%m-%d` | `%T` | `%H:%M:%S` |
| `%%` | a percent sign | | |

The names of days and months are English.

### Zones

`local()` is the time in the zone the machine is set to, which the `TZ`
environment variable overrides. A zone cannot be asked for by its name,
`Europe/Paris`: use `at_offset` where the offset is known. The calendar is
the Gregorian one for every year, and a time is within about 290 years of
1970.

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
