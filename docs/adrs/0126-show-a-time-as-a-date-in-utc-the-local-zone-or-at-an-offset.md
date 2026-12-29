# 0126: Show a time as a date, in UTC, the local zone, or at an offset

## Status

Accepted

## Context

A native program's `time::Time` was a count of nanoseconds and nothing
more (ADR 0097). A program could not print the date, write a timestamp
in a log, read one from JSON, or show when a file was changed, without
doing the calendar itself.

Go's `Time` carries a zone, has a method for each field, and lays out
text by an example date (`2006-01-02`). Rust leaves dates to `chrono`,
which has a `DateTime<Tz>` and `strftime` letters. Odin splits a `Time`
from a `datetime.DateTime` of fields. C has `struct tm` and `strftime`.

## Decision

A `Time` stays a point in time with no zone. A `DateTime` is the fields a
calendar and a clock show at that time somewhere:

```ard
struct DateTime {
  year: Int, month: Int, day: Int,
  hour: Int, minute: Int, second: Int, nanosecond: Int,
  offset: Int,   // seconds east of UTC
  zone: Str,     // "UTC", "CEST", or empty
}

impl Time {
  fn utc() DateTime
  fn local() DateTime
  fn at_offset(seconds: Int) DateTime
  fn to_str() Str
}

impl DateTime {
  fn time() Time
  fn weekday() Int
  fn year_day() Int
  fn to_str() Str
  fn format(layout: Str) Str
}

fn date(year: Int, month: Int, day_of_month: Int, hour: Int?, minute: Int?, second: Int?) DateTime
fn parse(text: Str) Time!Str
```

- **Two types, as Odin has.** Arithmetic and comparison are on `Time`,
  where they have one answer. A `DateTime` is for showing a time and for
  building one from fields. A program that never shows a date pays
  nothing for zones.
- **The fields are a struct**, so a date is built by writing them, and one
  field is changed by assigning it. `time()` carries a field that is out
  of its range over into the next, as Go's `Date` does, so adding a month
  or thirty days is arithmetic on a field.
- **`to_str` and `parse` are RFC 3339.** It is what JSON APIs, logs and
  configuration files carry, it sorts as text, and it has one reading.
  `parse` takes nothing else: reading a date in a layout of the program's
  own is not there yet.
- **`format` takes `strftime` letters.** They are what C, Python, Ruby,
  `date(1)` and `chrono` use, so most people have met them. Go's example
  date reads well and is hard to remember: whether the hour is `15` or
  `03` has to be looked up. The names of days and months are English.
- **The local zone comes from the system**, through `localtime_r`, at the
  time asked about, so daylight saving is right for a date in the past.
  The calendar arithmetic is in Ard and is the same on every system.
- **No zones by name.** `Europe/Paris` needs the zone database, which a
  system may not have installed. A fixed offset covers a timestamp that
  carries its own.

## Consequences

- A program prints and reads timestamps, and `ls -l` can show when a file
  was changed.
- A time is within about 290 years of 1970, since it is nanoseconds in an
  `Int`.
- There is no type for a date without a time of day, or for a length of
  time in months. A length of time stays an `Int` of nanoseconds, and
  `time::day` joins the units.
