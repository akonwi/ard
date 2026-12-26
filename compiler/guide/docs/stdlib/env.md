---
title: ard/env
description: What the program was started with, on the native target.
---

`ard/env` is part of the [native target](/advanced/native-target/).

```ard
use ard/env
use ard/io

fn main() {
  io::print("started as {env::program()}")
  for argument in env::args() {
    io::print("  {argument}")
  }
  io::print("home is {env::get("HOME").or("not set")}")
}
```

### `args() [Str]`

The arguments the program was given, without its own name.

### `program() Str`

The name the program was started by.

### `get(name: Str) Str?`

The value of an environment variable, if it is set. A variable set to
nothing is set.
