---
title: List
description: Built-in list type syntax and methods.
---

Lists are Ard's growable ordered collections. A list type is written `[T]`, where `T` is the element type.

```ard
let numbers: [Int] = [1, 2, 3]
let names: [Str] = ["Ada", "Grace"]
```

## Elements by index

`xs[i]` is the element at index `i`, counting from 0. The program stops when
there is no element there, with a message such as `index out of range [5]
with length 3`. Use [`at`](#fn-atindex-int-t) when an index may be out of
range and the program should go on.

```ard
let values = [10, 20, 30]
let first = values[0]                  // 10
let last = values[values.size() - 1]   // 30
```

`xs[i] = value` writes an element where `set` may: through a `&mut` pointer
to the list, or, in a project with the collector off, through a `mut`
binding. `xs[i] =+ 1` and `xs[i] =- 1` change one in place.

An element is changed where it is held, as a field is, so the same goes for
what is inside it:

```ard
fn update(grid: &mut [[Int]], points: &mut [Point]) {
  grid[0][1] = 5        // an element of an element
  grid[1].push(7)       // a list inside the list grows
  points[2].x = 10      // a field of an element
}
```

`&mut xs[i]` is a pointer to the element in the list. If the list then grows
past its room, it moves its elements to new storage and the pointer still
points at the old one, as in Go: take the pointer again after growing the list.

```ard
fn bump(point: &mut Point) {
  point.x =+ 1
}

bump(&mut points[0])   // points[0].x is one more
```

```ard
fn double(values: &mut [Int]) {
  for i in 0..(values.size() - 1) {
    values[i] = values[i] * 2
  }
}
```

## Methods

### `fn size() Int`

Return the number of elements.

```ard
let count = [1, 2, 3].size() // 3
```

### `fn at(index: Int) T?`

Return the element at `index`, or `Maybe::new<T>()` if the index is out of bounds. To stop the program instead, write `values[index]`.

```ard
let values = [10, 20]
let first = values.at(0).or(0) // 10
let missing = values.at(9)     // Int?
```

### `fn slice(start: Int?, end: Int?) Slice<T>?`

Return a fixed-length shared view over a checked, half-open range. Both bounds are optional:

```ard
let values = [10, 20, 30, 40]
let tail = values.slice(start: 1)               // Slice<Int>?
let head = values.slice(end: 3)                 // Slice<Int>?
let middle = values.slice(start: 1, end: 3)     // Slice<Int>?
```

Invalid bounds return `none`. See [`Slice<T>`](/stdlib/slice-type/) for aliasing, mutation, copying, and Go interop semantics.

### `fn push(value: T) Int`

Append `value` through a `&mut [T]` pointer and return the new length.

```ard
let values = &mut [1]
let size = values.push(42)
```

### `fn append(items: [T], start: Int?, end: Int?) Int`

Append the items of another list through a `&mut [T]` pointer and return the new length. With `start` and `end`, only the items from `start` up to `end` are appended. Bounds outside the other list are brought in to it, and a range that ends before it starts appends nothing.

```ard
let values = &mut [1]
let more = [2, 3, 4, 5]
values.append(more)            // 1 2 3 4 5
values.append(more, 1, 3)      // then 3 4
values.append(more, start: 3)  // then 5
```

This is the way to add many items at once: it grows the list once and copies the items together.

### `fn pop() T?`

Take the last item off the list through a `&mut [T]` pointer and return it. An empty list gives `none`.

```ard
let stack = &mut [1, 2, 3]
let top = stack.pop()   // some(3), and stack is 1 2
```

### `fn reserve(count: Int)`

Make room for at least `count` more items through a `&mut [T]` pointer, so that adding them does not have to grow the list. Nothing else about the list changes.

```ard
let lines = &mut ["a", "b"]
lines.reserve(1_000)   // room for 1,000 more before it grows
```

[`List::new(cap:)`](/stdlib/list/) makes a list that starts with room.

### `fn write(text: Str)`

For a list of bytes: add the bytes of a string through a `&mut [Byte]` pointer. It is what makes such a list a place to build text in; see [Building text](/guide/strings/#building-text).

```ard
let out: &mut [Byte] = &mut []
out.write("Hello, ")
out.write(name)
let greeting = Str::from(out.*)
```

### `fn prepend(value: T) Int`

Insert `value` at the beginning through a `&mut [T]` pointer and return the new length.

```ard
let values = &mut [2, 3]
values.prepend(1)
```

### `fn set(index: Int, value: T) Bool`

Replace the element at `index` through a `&mut [T]` pointer. Returns `true` if the index existed, or `false` if it was out of bounds.

```ard
let values = &mut [1, 2, 3]
let updated = values.set(1, 20)
```

### `fn swap(l: Int, r: Int)`

Swap two elements through a `&mut [T]` pointer.

```ard
let values = &mut [1, 2, 3]
values.swap(0, 2)
```

### `fn truncate(to: Int?)`

Keep only the first `to` items through a `&mut [T]` pointer, or none when `to` is left out. A size below zero is zero, and one at or past the end changes nothing. The list keeps its storage, so filling it again does not allocate until it outgrows what it had.

```ard
let buffer = &mut [1, 2, 3, 4]
buffer.truncate(to: 2)   // buffer is 1 2
buffer.truncate()        // buffer is empty
buffer.push(5)           // buffer is 5
```

### `fn sort(cmp: fn(T, T) Bool)`

Sort through a `&mut [T]` pointer using a comparison callback. The callback returns `true` when the first argument should come before the second.

```ard
let values = &mut [3, 1, 2]
values.sort(fn(a: Int, b: Int) Bool { a < b })
```

## Module helpers

The [`ard/list`](/stdlib/list/) module provides helper functions such as `list::map`, `list::keep`, and `list::find`. Import that module when you want those helpers; list methods are available without an import.
