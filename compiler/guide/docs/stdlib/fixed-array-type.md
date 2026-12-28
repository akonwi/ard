---
title: Array
description: Built-in array type syntax and methods.
---

Arrays are Ard's fixed-length ordered collections. An array type is written `[T; N]`, where `T` is the element type and `N` is the length.

```ard
let rgb: [Byte; 3] = [255, 128, 0]
let empty: [Int; 0] = []
```

The length is part of the type, so `[Byte; 3]` and `[Byte; 4]` are different types.

## Elements by index

`rgb[i]` is the element at index `i`, and the program stops when there is none. An array holds its elements in place, so `rgb[i] = value` writes one wherever the array can be written: in a `mut` binding, in a field of one, or through a `&mut` pointer. A copy of the array is not changed.

```ard
mut rgb: [Byte; 3] = [255, 128, 0]
let before = rgb
rgb[2] = 64
// rgb is [255, 128, 64], before is still [255, 128, 0]
```

## Methods

### `fn size() Int`

Return the array length.

```ard
let rgb: [Byte; 3] = [255, 128, 0]
let count = rgb.size() // 3
```

### `fn at(index: Int) T?`

Return the element at `index`, or `Maybe::new<T>()` if the index is out of bounds.

```ard
let rgb: [Byte; 3] = [255, 128, 0]
let zero: Byte = 0
let red = rgb.at(0).or(zero)
let missing = rgb.at(9) // Byte?
```

## Construction

Arrays use normal list literal syntax with an expected array type. The literal length must match exactly.

```ard
let point: [Int; 2] = [10, 20]
```

This is an error because the length does not match:

```ard
let point: [Int; 2] = [10, 20, 30]
```

## Lists vs arrays

Use `[T]` for growable lists and `[T; N]` for fixed-size arrays. There is no implicit list-to-array or array-to-list conversion.
