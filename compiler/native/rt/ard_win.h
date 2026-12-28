// What the Ard native runtime needs of Windows.
//
// The runtime is written to the calls that every other system it runs on
// has. This file gives Windows the ones it lacks, under the same names, so
// that the runtime reads the same for every system wherever the systems
// agree. Where Windows does a thing another way altogether, as it waits
// for sockets and starts programs, the runtime calls something here that
// is named for what it does.
//
// Three things hold all through:
//
//   Text is UTF-8. A path, an argument or a variable of the environment is
//   turned into the system's UTF-16 on the way in and back on the way out,
//   so no call here depends on the code page the machine is set to.
//
//   An error is a number of errno. What the system and its sockets report
//   in their own numbers is turned into the nearest of those, so that the
//   runtime says the same thing of the same failure on every system. One
//   with no counterpart keeps its own number above WIN_ERROR.
//
//   A path the system gives is written with "/". The system takes either
//   separator, and a program that takes paths apart looks for one kind.
#ifndef ARD_WIN_H
#define ARD_WIN_H

#ifndef _WIN32_WINNT
#define _WIN32_WINNT 0x0A00
#endif
#define WIN32_LEAN_AND_MEAN
#define _CRT_RAND_S
#define _FILE_OFFSET_BITS 64

#include <winsock2.h>
#include <ws2tcpip.h>
#include <windows.h>
#include <afunix.h>
#include <shellapi.h>
#include <winioctl.h>

#include <errno.h>
#include <fcntl.h>
#include <io.h>
#include <limits.h>
#include <malloc.h>
#include <math.h>
#include <pthread.h>
#include <sched.h>
#include <setjmp.h>
#include <signal.h>
#include <stdatomic.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/stat.h>
#include <sys/types.h>
#include <time.h>
#include <unistd.h>

// ---------------------------------------------------------------------------
// Errors
// ---------------------------------------------------------------------------

// An error of the system's that errno has no number for is this much more
// than the system's own.
#define WIN_ERROR 100000

// win_errno is the number of errno nearest to an error of the system's or
// of its sockets.
static int win_errno(DWORD code) {
  switch (code) {
  case ERROR_SUCCESS: return 0;
  case ERROR_FILE_NOT_FOUND:
  case ERROR_PATH_NOT_FOUND:
  case ERROR_INVALID_DRIVE:
  case ERROR_BAD_NETPATH:
  case ERROR_BAD_NET_NAME:
  case ERROR_INVALID_NAME:
  case ERROR_BAD_PATHNAME:
  case ERROR_MOD_NOT_FOUND: return ENOENT;
  case ERROR_ACCESS_DENIED:
  case ERROR_SHARING_VIOLATION:
  case ERROR_LOCK_VIOLATION:
  case ERROR_WRITE_PROTECT:
  case ERROR_CANNOT_MAKE:
  case ERROR_PRIVILEGE_NOT_HELD: return EACCES;
  case ERROR_FILE_EXISTS:
  case ERROR_ALREADY_EXISTS: return EEXIST;
  case ERROR_DIR_NOT_EMPTY: return ENOTEMPTY;
  case ERROR_DIRECTORY: return ENOTDIR;
  case ERROR_NOT_ENOUGH_MEMORY:
  case ERROR_OUTOFMEMORY: return ENOMEM;
  case ERROR_TOO_MANY_OPEN_FILES: return EMFILE;
  case ERROR_INVALID_HANDLE: return EBADF;
  case ERROR_INVALID_PARAMETER:
  case ERROR_INVALID_FUNCTION:
  case ERROR_NEGATIVE_SEEK: return EINVAL;
  case ERROR_NOT_SAME_DEVICE: return EXDEV;
  case ERROR_DISK_FULL:
  case ERROR_HANDLE_DISK_FULL: return ENOSPC;
  case ERROR_BROKEN_PIPE:
  case ERROR_NO_DATA:
  case ERROR_PIPE_NOT_CONNECTED: return EPIPE;
  case ERROR_FILENAME_EXCED_RANGE:
  case ERROR_BUFFER_OVERFLOW: return ENAMETOOLONG;
  case ERROR_NOT_SUPPORTED:
  case ERROR_CALL_NOT_IMPLEMENTED: return ENOSYS;
  case ERROR_BAD_EXE_FORMAT:
  case ERROR_EXE_MACHINE_TYPE_MISMATCH: return ENOEXEC;
  case ERROR_NOT_A_REPARSE_POINT: return EINVAL;
  case ERROR_BUSY:
  case ERROR_PIPE_BUSY: return EBUSY;
  case ERROR_NOT_READY: return EAGAIN;
  case ERROR_OPERATION_ABORTED: return ECANCELED;

  case WSAEINTR: return EINTR;
  case WSAEBADF: return EBADF;
  case WSAEACCES: return EACCES;
  case WSAEFAULT: return EFAULT;
  case WSAEINVAL: return EINVAL;
  case WSAEMFILE: return EMFILE;
  case WSAEWOULDBLOCK: return EAGAIN;
  case WSAEINPROGRESS: return EINPROGRESS;
  case WSAEALREADY: return EALREADY;
  case WSAENOTSOCK: return ENOTSOCK;
  case WSAEDESTADDRREQ: return EDESTADDRREQ;
  case WSAEMSGSIZE: return EMSGSIZE;
  case WSAEPROTOTYPE: return EPROTOTYPE;
  case WSAENOPROTOOPT: return ENOPROTOOPT;
  case WSAEPROTONOSUPPORT: return EPROTONOSUPPORT;
  case WSAEOPNOTSUPP: return EOPNOTSUPP;
  case WSAEAFNOSUPPORT:
  case WSAESOCKTNOSUPPORT:
  case WSAEPFNOSUPPORT: return EAFNOSUPPORT;
  case WSAEADDRINUSE: return EADDRINUSE;
  case WSAEADDRNOTAVAIL: return EADDRNOTAVAIL;
  case WSAENETDOWN: return ENETDOWN;
  case WSAENETUNREACH: return ENETUNREACH;
  case WSAENETRESET: return ENETRESET;
  case WSAECONNABORTED: return ECONNABORTED;
  case WSAECONNRESET:
  case WSAEDISCON: return ECONNRESET;
  case WSAENOBUFS: return ENOBUFS;
  case WSAEISCONN: return EISCONN;
  case WSAENOTCONN: return ENOTCONN;
  case WSAESHUTDOWN: return EPIPE;
  case WSAETIMEDOUT: return ETIMEDOUT;
  case WSAECONNREFUSED: return ECONNREFUSED;
  case WSAELOOP: return ELOOP;
  case WSAENAMETOOLONG: return ENAMETOOLONG;
  case WSAEHOSTUNREACH: return EHOSTUNREACH;
  case WSAENOTEMPTY: return ENOTEMPTY;
  }
  return WIN_ERROR + (int)code;
}

static int win_last(void) { return win_errno(GetLastError()); }

// win_failed leaves the error of the call that just failed in errno, and
// returns -1 for the call to return.
static int win_failed(void) {
  errno = win_last();
  return -1;
}

// win_error_text writes what an error is called: for one of errno's, what
// every other system calls it, and for one of this system's own, what this
// system does.
static void win_error_text(int code, char *out, size_t size) {
  const char *text = NULL;
  switch (code) {
  case EPERM: text = "Operation not permitted"; break;
  case ENOENT: text = "No such file or directory"; break;
  case EINTR: text = "Interrupted system call"; break;
  case EIO: text = "Input/output error"; break;
  case ENOEXEC: text = "Exec format error"; break;
  case EBADF: text = "Bad file descriptor"; break;
  case EAGAIN: text = "Resource temporarily unavailable"; break;
  case ENOMEM: text = "Cannot allocate memory"; break;
  case EACCES: text = "Permission denied"; break;
  case EFAULT: text = "Bad address"; break;
  case EBUSY: text = "Device or resource busy"; break;
  case EEXIST: text = "File exists"; break;
  case EXDEV: text = "Invalid cross-device link"; break;
  case ENOTDIR: text = "Not a directory"; break;
  case EISDIR: text = "Is a directory"; break;
  case EINVAL: text = "Invalid argument"; break;
  case EMFILE: text = "Too many open files"; break;
  case EFBIG: text = "File too large"; break;
  case ENOSPC: text = "No space left on device"; break;
  case ESPIPE: text = "Illegal seek"; break;
  case EROFS: text = "Read-only file system"; break;
  case EPIPE: text = "Broken pipe"; break;
  case ENAMETOOLONG: text = "File name too long"; break;
  case ENOSYS: text = "Function not implemented"; break;
  case ENOTEMPTY: text = "Directory not empty"; break;
  case ELOOP: text = "Too many levels of symbolic links"; break;
  case ECANCELED: text = "Operation canceled"; break;
  case EADDRINUSE: text = "Address already in use"; break;
  case EADDRNOTAVAIL: text = "Cannot assign requested address"; break;
  case EAFNOSUPPORT: text = "Address family not supported by protocol"; break;
  case EALREADY: text = "Operation already in progress"; break;
  case ECONNABORTED: text = "Software caused connection abort"; break;
  case ECONNREFUSED: text = "Connection refused"; break;
  case ECONNRESET: text = "Connection reset by peer"; break;
  case EDESTADDRREQ: text = "Destination address required"; break;
  case EHOSTUNREACH: text = "No route to host"; break;
  case EINPROGRESS: text = "Operation now in progress"; break;
  case EISCONN: text = "Transport endpoint is already connected"; break;
  case EMSGSIZE: text = "Message too long"; break;
  case ENETDOWN: text = "Network is down"; break;
  case ENETRESET: text = "Network dropped connection on reset"; break;
  case ENETUNREACH: text = "Network is unreachable"; break;
  case ENOBUFS: text = "No buffer space available"; break;
  case ENOPROTOOPT: text = "Protocol not available"; break;
  case ENOTCONN: text = "Transport endpoint is not connected"; break;
  case ENOTSOCK: text = "Socket operation on non-socket"; break;
  case EOPNOTSUPP: text = "Operation not supported"; break;
  case EPROTONOSUPPORT: text = "Protocol not supported"; break;
  case EPROTOTYPE: text = "Protocol wrong type for socket"; break;
  case ETIMEDOUT: text = "Connection timed out"; break;
  }
  if (text) {
    snprintf(out, size, "%s", text);
    return;
  }
  if (code >= WIN_ERROR) {
    wchar_t wide[512];
    DWORD n = FormatMessageW(FORMAT_MESSAGE_FROM_SYSTEM | FORMAT_MESSAGE_IGNORE_INSERTS, NULL, (DWORD)(code - WIN_ERROR), 0,
                             wide, 512, NULL);
    // The system ends what it says with a full stop and a new line.
    while (n > 0 && (wide[n - 1] == L'\n' || wide[n - 1] == L'\r' || wide[n - 1] == L'.' || wide[n - 1] == L' ')) n--;
    int len = n > 0 ? WideCharToMultiByte(CP_UTF8, 0, wide, (int)n, out, (int)size - 1, NULL, NULL) : 0;
    if (len > 0) {
      out[len] = 0;
      return;
    }
    snprintf(out, size, "error %d of the system", code - WIN_ERROR);
    return;
  }
  if (strerror_s(out, size, code) != 0) snprintf(out, size, "error %d", code);
}

// ---------------------------------------------------------------------------
// Text
// ---------------------------------------------------------------------------

// win_wide writes UTF-8 as the UTF-16 the system takes, into room for `cap`
// units. It returns 0 or the error.
static int win_wide(const char *text, wchar_t *out, int cap) {
  if (MultiByteToWideChar(CP_UTF8, MB_ERR_INVALID_CHARS, text, -1, out, cap) > 0) return 0;
  return GetLastError() == ERROR_INSUFFICIENT_BUFFER ? ENAMETOOLONG : EINVAL;
}

// win_narrow writes the system's UTF-16 as UTF-8 into room for `cap`
// bytes. It returns 0 or the error.
static int win_narrow(const wchar_t *text, char *out, int cap) {
  if (WideCharToMultiByte(CP_UTF8, 0, text, -1, out, cap, NULL, NULL) > 0) return 0;
  return GetLastError() == ERROR_INSUFFICIENT_BUFFER ? ENAMETOOLONG : EINVAL;
}

// win_narrow_new is the same in memory from malloc, or NULL.
static char *win_narrow_new(const wchar_t *text) {
  int size = WideCharToMultiByte(CP_UTF8, 0, text, -1, NULL, 0, NULL, NULL);
  char *out = size > 0 ? malloc((size_t)size) : NULL;
  if (out && WideCharToMultiByte(CP_UTF8, 0, text, -1, out, size, NULL, NULL) <= 0) {
    free(out);
    out = NULL;
  }
  return out;
}

static wchar_t *win_wide_new(const char *text) {
  int size = MultiByteToWideChar(CP_UTF8, MB_ERR_INVALID_CHARS, text, -1, NULL, 0);
  wchar_t *out = size > 0 ? malloc((size_t)size * sizeof *out) : NULL;
  if (out && MultiByteToWideChar(CP_UTF8, MB_ERR_INVALID_CHARS, text, -1, out, size) <= 0) {
    free(out);
    out = NULL;
  }
  return out;
}

static void win_slashes(char *path) {
  for (; *path; path++) {
    if (*path == '\\') *path = '/';
  }
}

// ---------------------------------------------------------------------------
// What is at a path
// ---------------------------------------------------------------------------

#ifndef S_IFLNK
#define S_IFLNK 0xA000
#endif
#ifndef S_IFSOCK
#define S_IFSOCK 0xC000
#endif
#undef S_ISLNK
#undef S_ISSOCK
#define S_ISLNK(mode) (((mode) & S_IFMT) == S_IFLNK)
#define S_ISSOCK(mode) (((mode) & S_IFMT) == S_IFSOCK)

// What the runtime reads of a file. The system has no users and groups by
// number, so a file's are 0, and it keeps one permission, whether the file
// may be written.
struct win_stat {
  uint64_t st_dev, st_ino;
  uint32_t st_mode, st_nlink, st_uid, st_gid;
  int64_t st_size, st_blocks;
  struct timespec st_mtim;
};

#ifndef IO_REPARSE_TAG_AF_UNIX
#define IO_REPARSE_TAG_AF_UNIX 0x80000023
#endif

// Between 1601, where the system counts from, and 1970, in units of 100
// nanoseconds.
#define WIN_EPOCH 116444736000000000LL

static struct timespec win_time(FILETIME from) {
  int64_t ticks = ((int64_t)from.dwHighDateTime << 32 | from.dwLowDateTime) - WIN_EPOCH;
  int64_t seconds = ticks / 10000000, rest = ticks % 10000000;
  if (rest < 0) {
    seconds--;
    rest += 10000000;
  }
  return (struct timespec){.tv_sec = (time_t)seconds, .tv_nsec = (long)(rest * 100)};
}

static uint32_t win_mode(DWORD attributes, DWORD tag) {
  uint32_t mode;
  if (attributes & FILE_ATTRIBUTE_REPARSE_POINT && (tag == IO_REPARSE_TAG_SYMLINK || tag == IO_REPARSE_TAG_MOUNT_POINT))
    mode = S_IFLNK | 0777;
  else if (attributes & FILE_ATTRIBUTE_REPARSE_POINT && tag == IO_REPARSE_TAG_AF_UNIX) mode = S_IFSOCK | 0666;
  else if (attributes & FILE_ATTRIBUTE_DIRECTORY) mode = S_IFDIR | 0777;
  else mode = S_IFREG | 0666;
  if (attributes & FILE_ATTRIBUTE_READONLY) mode &= ~(uint32_t)0222;
  return mode;
}

// win_stat_handle fills in what an open file is.
static int win_stat_handle(HANDLE h, struct win_stat *st) {
  memset(st, 0, sizeof *st);
  DWORD type = GetFileType(h);
  if (type == FILE_TYPE_CHAR || type == FILE_TYPE_PIPE) {
    st->st_mode = (type == FILE_TYPE_CHAR ? S_IFCHR : S_IFIFO) | 0666;
    st->st_nlink = 1;
    return 0;
  }
  BY_HANDLE_FILE_INFORMATION info;
  if (!GetFileInformationByHandle(h, &info)) return win_failed();
  FILE_ATTRIBUTE_TAG_INFO tag = {0};
  if (info.dwFileAttributes & FILE_ATTRIBUTE_REPARSE_POINT)
    GetFileInformationByHandleEx(h, FileAttributeTagInfo, &tag, sizeof tag);
  st->st_mode = win_mode(info.dwFileAttributes, tag.ReparseTag);
  st->st_size = (int64_t)info.nFileSizeHigh << 32 | info.nFileSizeLow;
  st->st_blocks = (st->st_size + 4095) / 4096 * 8;
  st->st_nlink = info.nNumberOfLinks;
  st->st_ino = (uint64_t)info.nFileIndexHigh << 32 | info.nFileIndexLow;
  st->st_dev = info.dwVolumeSerialNumber;
  st->st_mtim = win_time(info.ftLastWriteTime);
  return 0;
}

static int win_stat_path(const char *path, struct win_stat *st, int follow) {
  wchar_t wide[PATH_MAX];
  int err = win_wide(path, wide, PATH_MAX);
  if (err) {
    errno = err;
    return -1;
  }
  // Asked for nothing but what the file is, a file can be looked at
  // whoever else has it open, and a directory can be opened at all.
  HANDLE h = CreateFileW(wide, FILE_READ_ATTRIBUTES, FILE_SHARE_READ | FILE_SHARE_WRITE | FILE_SHARE_DELETE, NULL,
                         OPEN_EXISTING, FILE_FLAG_BACKUP_SEMANTICS | (follow ? 0 : FILE_FLAG_OPEN_REPARSE_POINT), NULL);
  if (h == INVALID_HANDLE_VALUE) {
    DWORD why = GetLastError();
    // A file the system keeps to itself still says this much to a search
    // of the directory it is in, which names it and nothing else when it
    // is asked for a path with no pattern in it.
    WIN32_FIND_DATAW data;
    HANDLE search = INVALID_HANDLE_VALUE;
    if ((why == ERROR_ACCESS_DENIED || why == ERROR_SHARING_VIOLATION) && !wcspbrk(wide, L"*?"))
      search = FindFirstFileW(wide, &data);
    if (search != INVALID_HANDLE_VALUE) {
      FindClose(search);
      uint32_t mode = win_mode(data.dwFileAttributes, data.dwReserved0);
      // That is of the link itself, and says nothing of what a link leads
      // to, which could not be opened.
      if (!(follow && S_ISLNK(mode))) {
        memset(st, 0, sizeof *st);
        st->st_mode = mode;
        st->st_size = (int64_t)data.nFileSizeHigh << 32 | data.nFileSizeLow;
        st->st_blocks = (st->st_size + 4095) / 4096 * 8;
        st->st_nlink = 1;
        st->st_mtim = win_time(data.ftLastWriteTime);
        return 0;
      }
    }
    errno = win_errno(why);
    return -1;
  }
  int result = win_stat_handle(h, st);
  CloseHandle(h);
  return result;
}

static int win_stat(const char *path, struct win_stat *st) { return win_stat_path(path, st, 1); }
static int win_lstat(const char *path, struct win_stat *st) { return win_stat_path(path, st, 0); }

static int win_fstat(int fd, struct win_stat *st) {
  HANDLE h = (HANDLE)_get_osfhandle(fd);
  if (h == INVALID_HANDLE_VALUE) {
    errno = EBADF;
    return -1;
  }
  return win_stat_handle(h, st);
}

#define stat win_stat
#define lstat win_lstat
#define fstat win_fstat

static DWORD win_attributes(const char *path, wchar_t *wide) {
  int err = win_wide(path, wide, PATH_MAX);
  if (err) {
    SetLastError(err == ENAMETOOLONG ? ERROR_FILENAME_EXCED_RANGE : ERROR_INVALID_NAME);
    return INVALID_FILE_ATTRIBUTES;
  }
  return GetFileAttributesW(wide);
}

// ---------------------------------------------------------------------------
// Files
// ---------------------------------------------------------------------------

#ifndef O_CLOEXEC
#define O_CLOEXEC _O_NOINHERIT
#endif

// win_open opens a file as it is, with no line endings changed, and so
// that it can be renamed or removed while it is open, as on other systems.
static int win_open(const char *path, int flags, int mode) {
  wchar_t wide[PATH_MAX];
  int err = win_wide(path, wide, PATH_MAX);
  if (err) {
    errno = err;
    return -1;
  }
  DWORD access = 0, creation = OPEN_EXISTING;
  switch (flags & (O_RDONLY | O_WRONLY | O_RDWR)) {
  case O_RDONLY: access = GENERIC_READ; break;
  case O_WRONLY: access = GENERIC_WRITE; break;
  default: access = GENERIC_READ | GENERIC_WRITE; break;
  }
  // A file opened to be added to is written at its end by the system, so
  // that two programs adding to it do not write over each other.
  // One that is also emptied has to be writable anywhere for that.
  if (flags & O_APPEND && !(flags & O_TRUNC))
    access = (access & ~(DWORD)GENERIC_WRITE) | FILE_APPEND_DATA | FILE_WRITE_ATTRIBUTES | SYNCHRONIZE;
  if (flags & O_CREAT) creation = flags & O_EXCL ? CREATE_NEW : flags & O_TRUNC ? CREATE_ALWAYS : OPEN_ALWAYS;
  else if (flags & O_TRUNC) creation = TRUNCATE_EXISTING;
  DWORD attributes = flags & O_CREAT && !(mode & 0200) ? FILE_ATTRIBUTE_READONLY : FILE_ATTRIBUTE_NORMAL;
  HANDLE h = CreateFileW(wide, access, FILE_SHARE_READ | FILE_SHARE_WRITE | FILE_SHARE_DELETE, NULL, creation, attributes,
                         NULL);
  if (h == INVALID_HANDLE_VALUE) {
    DWORD why = GetLastError();
    DWORD there = why == ERROR_ACCESS_DENIED ? GetFileAttributesW(wide) : INVALID_FILE_ATTRIBUTES;
    errno = there != INVALID_FILE_ATTRIBUTES && there & FILE_ATTRIBUTE_DIRECTORY ? EISDIR : win_errno(why);
    return -1;
  }
  int fd = _open_osfhandle((intptr_t)h, _O_BINARY | _O_NOINHERIT | (flags & (O_APPEND | O_RDONLY)));
  if (fd < 0) {
    int kept = errno;
    CloseHandle(h);
    errno = kept;
  }
  return fd;
}

// The system reads and writes at most this much in a call.
#define WIN_IO_MAX ((size_t)1 << 30)

static ssize_t win_read(int fd, void *data, size_t len) {
  int n = _read(fd, data, (unsigned)(len > WIN_IO_MAX ? WIN_IO_MAX : len));
  // The other end of a pipe closing is the end of what it wrote.
  if (n < 0 && errno == EPIPE) return 0;
  return n;
}

static ssize_t win_write(int fd, const void *data, size_t len) {
  return _write(fd, data, (unsigned)(len > WIN_IO_MAX ? WIN_IO_MAX : len));
}

#define open(path, flags, mode) win_open(path, flags, mode)
#define read(fd, data, len) win_read(fd, data, len)
#define write(fd, data, len) win_write(fd, data, len)

struct iovec {
  void *iov_base;
  size_t iov_len;
};

// writev writes the parts as one call where they are small enough to be
// put together, and the first of them otherwise. It returns how much was
// written, as write does.
static ssize_t writev(int fd, const struct iovec *parts, int count) {
  uint8_t joined[8192];
  size_t len = 0;
  int first = -1;
  for (int i = 0; i < count; i++) {
    if (parts[i].iov_len == 0) continue;
    if (first < 0) first = i;
    if (len + parts[i].iov_len > sizeof joined) return win_write(fd, parts[first].iov_base, parts[first].iov_len);
    memcpy(joined + len, parts[i].iov_base, parts[i].iov_len);
    len += parts[i].iov_len;
  }
  return len > 0 ? win_write(fd, joined, len) : 0;
}

static int win_pipe(int ends[2]) { return _pipe(ends, 65536, _O_BINARY | _O_NOINHERIT); }
#define pipe(ends) win_pipe(ends)

static int win_mkdir(const char *path) {
  wchar_t wide[PATH_MAX];
  int err = win_wide(path, wide, PATH_MAX);
  if (err) {
    errno = err;
    return -1;
  }
  return CreateDirectoryW(wide, NULL) ? 0 : win_failed();
}
#define mkdir(path, mode) win_mkdir(path)

// win_remove removes a file, a link, or a directory with nothing in it.
static int win_remove(const char *path) {
  wchar_t wide[PATH_MAX];
  DWORD attributes = win_attributes(path, wide);
  if (attributes == INVALID_FILE_ATTRIBUTES) return win_failed();
  // A file that may not be written may not be removed either, which is not
  // so of any other system.
  if (attributes & FILE_ATTRIBUTE_READONLY) SetFileAttributesW(wide, attributes & ~(DWORD)FILE_ATTRIBUTE_READONLY);
  // A link to a directory is a directory to the system, and goes the way
  // one does, without what it leads to.
  BOOL gone = attributes & FILE_ATTRIBUTE_DIRECTORY ? RemoveDirectoryW(wide) : DeleteFileW(wide);
  if (gone) return 0;
  DWORD why = GetLastError();
  if (attributes & FILE_ATTRIBUTE_READONLY) SetFileAttributesW(wide, attributes);
  errno = win_errno(why);
  return -1;
}
#define remove(path) win_remove(path)
#define unlink(path) win_remove(path)

// win_remove_tree removes what is at a path and, of a directory,
// everything in it. A link is removed and not followed. It returns 0 or
// the error.
static int win_remove_tree_wide(wchar_t *path, size_t len, size_t cap) {
  DWORD attributes = GetFileAttributesW(path);
  if (attributes == INVALID_FILE_ATTRIBUTES) {
    int err = win_last();
    return err == ENOENT ? 0 : err;
  }
  if (attributes & FILE_ATTRIBUTE_READONLY) SetFileAttributesW(path, attributes & ~(DWORD)FILE_ATTRIBUTE_READONLY);
  if (!(attributes & FILE_ATTRIBUTE_DIRECTORY)) {
    if (DeleteFileW(path)) return 0;
    int err = win_last();
    // What could not be removed is left as it was.
    if (attributes & FILE_ATTRIBUTE_READONLY) SetFileAttributesW(path, attributes);
    return err == ENOENT ? 0 : err;
  }
  if (!(attributes & FILE_ATTRIBUTE_REPARSE_POINT)) {
    if (len + 3 > cap) return ENAMETOOLONG;
    memcpy(path + len, L"\\*", 3 * sizeof *path);
    WIN32_FIND_DATAW found;
    HANDLE search = FindFirstFileW(path, &found);
    path[len] = 0;
    if (search == INVALID_HANDLE_VALUE) return win_last();
    int err = 0;
    do {
      const wchar_t *name = found.cFileName;
      if (name[0] == L'.' && (name[1] == 0 || (name[1] == L'.' && name[2] == 0))) continue;
      size_t size = wcslen(name);
      if (len + 1 + size + 1 > cap) {
        err = ENAMETOOLONG;
        break;
      }
      path[len] = L'\\';
      memcpy(path + len + 1, name, (size + 1) * sizeof *path);
      err = win_remove_tree_wide(path, len + 1 + size, cap);
      path[len] = 0;
    } while (!err && FindNextFileW(search, &found));
    FindClose(search);
    if (err) return err;
  }
  if (RemoveDirectoryW(path)) return 0;
  int err = win_last();
  if (err == ENOENT) return 0;
  if (attributes & FILE_ATTRIBUTE_READONLY) SetFileAttributesW(path, attributes);
  return err;
}

static int win_remove_tree(const char *path) {
  // Room for the names below it, which may be longer than a path the
  // runtime is given.
  wchar_t wide[4096];
  int err = win_wide(path, wide, PATH_MAX);
  if (err) return err;
  return win_remove_tree_wide(wide, wcslen(wide), 4096);
}

// win_rename moves a file, onto another if one is there.
static int win_rename(const char *from, const char *to) {
  wchar_t wide_from[PATH_MAX], wide_to[PATH_MAX];
  int err = win_wide(from, wide_from, PATH_MAX);
  if (!err) err = win_wide(to, wide_to, PATH_MAX);
  if (err) {
    errno = err;
    return -1;
  }
  return MoveFileExW(wide_from, wide_to, MOVEFILE_REPLACE_EXISTING | MOVEFILE_COPY_ALLOWED) ? 0 : win_failed();
}
#define rename(from, to) win_rename(from, to)

// The one permission the system keeps is whether a file may be written.
static int win_chmod(const char *path, int mode) {
  wchar_t wide[PATH_MAX];
  DWORD attributes = win_attributes(path, wide);
  if (attributes == INVALID_FILE_ATTRIBUTES) return win_failed();
  DWORD wanted = mode & 0200 ? attributes & ~(DWORD)FILE_ATTRIBUTE_READONLY : attributes | FILE_ATTRIBUTE_READONLY;
  if (wanted == attributes || SetFileAttributesW(wide, wanted)) return 0;
  return win_failed();
}
#define chmod(path, mode) win_chmod(path, mode)

// win_set_modified sets when a file was last changed, in nanoseconds since
// 1970. It returns 0 or the error.
static int win_set_modified(const char *path, int64_t unix_nanos) {
  wchar_t wide[PATH_MAX];
  int err = win_wide(path, wide, PATH_MAX);
  if (err) return err;
  HANDLE h = CreateFileW(wide, FILE_WRITE_ATTRIBUTES, FILE_SHARE_READ | FILE_SHARE_WRITE | FILE_SHARE_DELETE, NULL,
                         OPEN_EXISTING, FILE_FLAG_BACKUP_SEMANTICS, NULL);
  if (h == INVALID_HANDLE_VALUE) return win_last();
  // Rounded down to what the system counts in.
  int64_t ticks = unix_nanos / 100;
  if (unix_nanos % 100 < 0) ticks--;
  ticks += WIN_EPOCH;
  FILETIME at = {(DWORD)(uint64_t)ticks, (DWORD)((uint64_t)ticks >> 32)};
  err = SetFileTime(h, NULL, NULL, &at) ? 0 : win_last();
  CloseHandle(h);
  return err;
}

// What the system keeps for a link, which it has no call to read.
typedef struct win_reparse {
  ULONG tag;
  USHORT length, reserved;
  union {
    struct {
      USHORT substitute_at, substitute_len, print_at, print_len;
      ULONG flags;
      WCHAR text[1];
    } symlink;
    struct {
      USHORT substitute_at, substitute_len, print_at, print_len;
      WCHAR text[1];
    } mount;
  } of;
} win_reparse;

// readlink writes the path a link holds, without a 0 after it, and returns
// its length.
static ssize_t readlink(const char *path, char *out, size_t size) {
  wchar_t wide[PATH_MAX];
  int err = win_wide(path, wide, PATH_MAX);
  if (err) {
    errno = err;
    return -1;
  }
  HANDLE h = CreateFileW(wide, FILE_READ_ATTRIBUTES, FILE_SHARE_READ | FILE_SHARE_WRITE | FILE_SHARE_DELETE, NULL,
                         OPEN_EXISTING, FILE_FLAG_BACKUP_SEMANTICS | FILE_FLAG_OPEN_REPARSE_POINT, NULL);
  if (h == INVALID_HANDLE_VALUE) return win_failed();
  union {
    win_reparse link;
    uint8_t room[16384];
  } data;
  DWORD got = 0;
  if (!DeviceIoControl(h, FSCTL_GET_REPARSE_POINT, NULL, 0, &data, sizeof data, &got, NULL)) {
    int why = win_last();
    CloseHandle(h);
    errno = why;
    return -1;
  }
  CloseHandle(h);
  const WCHAR *text;
  USHORT at, len;
  if (got < offsetof(win_reparse, of)) {
    errno = EINVAL;
    return -1;
  }
  if (data.link.tag == IO_REPARSE_TAG_SYMLINK) {
    text = data.link.of.symlink.text;
    at = data.link.of.symlink.print_len ? data.link.of.symlink.print_at : data.link.of.symlink.substitute_at;
    len = data.link.of.symlink.print_len ? data.link.of.symlink.print_len : data.link.of.symlink.substitute_len;
  } else if (data.link.tag == IO_REPARSE_TAG_MOUNT_POINT) {
    text = data.link.of.mount.text;
    at = data.link.of.mount.print_len ? data.link.of.mount.print_at : data.link.of.mount.substitute_at;
    len = data.link.of.mount.print_len ? data.link.of.mount.print_len : data.link.of.mount.substitute_len;
  } else {
    errno = EINVAL;
    return -1;
  }
  // The path has to lie in what the system gave back.
  if ((const uint8_t *)text + at + len > data.room + got || at % sizeof(WCHAR) || len % sizeof(WCHAR)) {
    errno = EINVAL;
    return -1;
  }
  text += at / sizeof(WCHAR);
  int units = len / (int)sizeof(WCHAR);
  // A path the system wrote for itself starts with how it names any path,
  // and names one on another machine in a way of its own.
  int shared = 0;
  if (units >= 4 && text[0] == L'\\' && text[1] == L'?' && text[2] == L'?' && text[3] == L'\\') {
    text += 4;
    units -= 4;
    if (units >= 4 && text[0] == L'U' && text[1] == L'N' && text[2] == L'C' && text[3] == L'\\') {
      text += 3;
      units -= 3;
      shared = 1;
    }
  }
  if (shared && size > 0) *out = '/';
  int n = units > 0 ? WideCharToMultiByte(CP_UTF8, 0, text, units, out + shared, (int)size - shared, NULL, NULL) : 0;
  if (units > 0 && n <= 0) {
    errno = ENAMETOOLONG;
    return -1;
  }
  n += shared;
  for (int i = 0; i < n; i++) {
    if (out[i] == '\\') out[i] = '/';
  }
  return n;
}

#ifndef SYMBOLIC_LINK_FLAG_ALLOW_UNPRIVILEGED_CREATE
#define SYMBOLIC_LINK_FLAG_ALLOW_UNPRIVILEGED_CREATE 0x2
#endif

// symlink makes a link at `path` that holds `target`. The system has to be
// told when it makes a link whether the link leads to a directory, so the
// target is looked at, from where the link is.
static int symlink(const char *target, const char *path) {
  wchar_t wide_target[PATH_MAX], wide_path[PATH_MAX], from_link[2 * PATH_MAX];
  int err = win_wide(target, wide_target, PATH_MAX);
  if (!err) err = win_wide(path, wide_path, PATH_MAX);
  if (err) {
    errno = err;
    return -1;
  }
  // A link is read by the system, which follows only its own separator.
  for (wchar_t *at = wide_target; *at; at++) {
    if (*at == L'/') *at = L'\\';
  }
  const wchar_t *looked = wide_target;
  int rooted = wide_target[0] == L'\\' || (wide_target[0] && wide_target[1] == L':');
  if (!rooted) {
    size_t dir = wcslen(wide_path);
    while (dir > 0 && wide_path[dir - 1] != L'\\' && wide_path[dir - 1] != L'/' && wide_path[dir - 1] != L':') dir--;
    memcpy(from_link, wide_path, dir * sizeof *from_link);
    wcscpy(from_link + dir, wide_target);
    looked = from_link;
  }
  DWORD there = GetFileAttributesW(looked);
  DWORD flags = there != INVALID_FILE_ATTRIBUTES && there & FILE_ATTRIBUTE_DIRECTORY ? SYMBOLIC_LINK_FLAG_DIRECTORY : 0;
  if (CreateSymbolicLinkW(wide_path, wide_target, flags | SYMBOLIC_LINK_FLAG_ALLOW_UNPRIVILEGED_CREATE)) return 0;
  // A system from before that could be asked for says so.
  if (GetLastError() == ERROR_INVALID_PARAMETER && CreateSymbolicLinkW(wide_path, wide_target, flags)) return 0;
  return win_failed();
}

static int link(const char *from, const char *to) {
  wchar_t wide_from[PATH_MAX], wide_to[PATH_MAX];
  int err = win_wide(from, wide_from, PATH_MAX);
  if (!err) err = win_wide(to, wide_to, PATH_MAX);
  if (err) {
    errno = err;
    return -1;
  }
  return CreateHardLinkW(wide_to, wide_from, NULL) ? 0 : win_failed();
}

// win_temp_name fills in the six X that end a path with letters and digits
// chosen at random.
static void win_temp_name(char *path) {
  static const char letters[] = "abcdefghijklmnopqrstuvwxyz0123456789";
  char *end = path + strlen(path);
  for (int i = 1; i <= 6; i++) {
    unsigned int any = 0;
    rand_s(&any);
    end[-i] = letters[any % (sizeof letters - 1)];
  }
}

// win_make_temp makes a file or a directory that was not there, at a path
// that ends in six X, which it fills in. It returns 0 or the error.
static int win_make_temp(char *path, int directory) {
  for (int tries = 0; tries < 100; tries++) {
    win_temp_name(path);
    wchar_t wide[PATH_MAX];
    int err = win_wide(path, wide, PATH_MAX);
    if (err) return err;
    if (directory) {
      if (CreateDirectoryW(wide, NULL)) return 0;
    } else {
      HANDLE h = CreateFileW(wide, GENERIC_WRITE, 0, NULL, CREATE_NEW, FILE_ATTRIBUTE_NORMAL, NULL);
      if (h != INVALID_HANDLE_VALUE) {
        CloseHandle(h);
        return 0;
      }
    }
    err = win_last();
    if (err != EEXIST) return err;
  }
  return EEXIST;
}

// win_temp_dir writes where temporary files go, with no separator after
// it, into room for PATH_MAX bytes.
static void win_temp_dir(char *out) {
  wchar_t wide[PATH_MAX];
  DWORD n = GetTempPathW(PATH_MAX, wide);
  if (n == 0 || n >= PATH_MAX || win_narrow(wide, out, PATH_MAX) != 0) strcpy(out, "C:/Windows/Temp");
  win_slashes(out);
  size_t len = strlen(out);
  if (len > 3 && out[len - 1] == '/') out[len - 1] = 0;
}

static char *win_getcwd(char *out, size_t size) {
  wchar_t wide[PATH_MAX];
  DWORD n = GetCurrentDirectoryW(PATH_MAX, wide);
  if (n == 0) {
    win_failed();
    return NULL;
  }
  int err = n >= PATH_MAX ? ENAMETOOLONG : win_narrow(wide, out, (int)size);
  if (err) {
    errno = err;
    return NULL;
  }
  win_slashes(out);
  return out;
}
#define getcwd(out, size) win_getcwd(out, size)

// win_full_path writes the path from the root of its drive that a path
// names, with every ".", ".." and repeated separator taken out, without
// looking at what is there. It returns 0 or the error.
static int win_full_path(const char *path, char *out, size_t size) {
  wchar_t wide[PATH_MAX], full[PATH_MAX];
  int err = win_wide(*path ? path : ".", wide, PATH_MAX);
  if (err) return err;
  DWORD n = GetFullPathNameW(wide, PATH_MAX, full, NULL);
  if (n == 0) return win_last();
  if (n >= PATH_MAX) return ENAMETOOLONG;
  err = win_narrow(full, out, (int)size);
  if (err) return err;
  win_slashes(out);
  size_t len = strlen(out);
  if (len > 3 && out[len - 1] == '/') out[len - 1] = 0;
  return 0;
}

// A directory is read a name at a time, each with what kind of thing it
// names, which the system says without being asked again.
#define DT_UNKNOWN 0
#define DT_FIFO 1
#define DT_CHR 2
#define DT_DIR 4
#define DT_BLK 6
#define DT_REG 8
#define DT_LNK 10
#define DT_SOCK 12

struct win_dirent {
  unsigned char d_type;
  char d_name[3 * MAX_PATH + 1];
};

typedef struct win_dir {
  HANDLE search;
  WIN32_FIND_DATAW found;
  int have; // the search holds a name that has not been given out
  struct win_dirent entry;
} win_dir;

static win_dir *win_opendir(const char *path) {
  wchar_t wide[PATH_MAX + 2];
  int err = win_wide(path, wide, PATH_MAX);
  if (err) {
    errno = err;
    return NULL;
  }
  size_t len = wcslen(wide);
  if (len > 0 && wide[len - 1] != L'\\' && wide[len - 1] != L'/' && wide[len - 1] != L':') wide[len++] = L'\\';
  wide[len++] = L'*';
  wide[len] = 0;
  win_dir *dir = malloc(sizeof *dir);
  if (!dir) {
    errno = ENOMEM;
    return NULL;
  }
  dir->search = FindFirstFileW(wide, &dir->found);
  if (dir->search == INVALID_HANDLE_VALUE) {
    DWORD why = GetLastError();
    wide[len - 1] = 0;
    DWORD there = GetFileAttributesW(wide);
    free(dir);
    // A file is found by the search for what is in it, as nothing.
    errno = there != INVALID_FILE_ATTRIBUTES && !(there & FILE_ATTRIBUTE_DIRECTORY) ? ENOTDIR : win_errno(why);
    return NULL;
  }
  dir->have = 1;
  return dir;
}

static struct win_dirent *win_readdir(win_dir *dir) {
  if (!dir->have) {
    if (!FindNextFileW(dir->search, &dir->found)) {
      DWORD why = GetLastError();
      errno = why == ERROR_NO_MORE_FILES ? 0 : win_errno(why);
      return NULL;
    }
  }
  dir->have = 0;
  const WIN32_FIND_DATAW *found = &dir->found;
  if (WideCharToMultiByte(CP_UTF8, 0, found->cFileName, -1, dir->entry.d_name, sizeof dir->entry.d_name, NULL, NULL) <= 0)
    dir->entry.d_name[0] = 0;
  // For a link the search says what kind in a place it keeps for that.
  uint32_t mode = win_mode(found->dwFileAttributes, found->dwReserved0);
  dir->entry.d_type = S_ISLNK(mode) ? DT_LNK : S_ISDIR(mode) ? DT_DIR : S_ISSOCK(mode) ? DT_SOCK : DT_REG;
  return &dir->entry;
}

static int win_closedir(win_dir *dir) {
  FindClose(dir->search);
  free(dir);
  return 0;
}

#define DIR win_dir
#define dirent win_dirent
#define opendir(path) win_opendir(path)
#define readdir(dir) win_readdir(dir)
#define closedir(dir) win_closedir(dir)

// ---------------------------------------------------------------------------
// Memory, time and the machine
// ---------------------------------------------------------------------------

// Memory that starts on a boundary is given back the way it was taken.
static int posix_memalign(void **out, size_t boundary, size_t size) {
  *out = _aligned_malloc(size, boundary);
  return *out ? 0 : ENOMEM;
}
#define aligned_free(memory) _aligned_free(memory)

static long win_processors(void) {
  DWORD count = GetActiveProcessorCount(ALL_PROCESSOR_GROUPS);
  return count > 0 ? (long)count : 1;
}

// win_local_zone says what the machine's zone is at a time: how far east
// of UTC in seconds, and its name in room for `size` bytes. It returns 0 if
// the time is one the system cannot say that of.
static int win_local_zone(int64_t unix_seconds, int64_t *offset, char *name, size_t size) {
  __time64_t at = (__time64_t)unix_seconds;
  struct tm local;
  if (_localtime64_s(&local, &at) != 0) return 0;
  int summer = local.tm_isdst > 0;
  // Read back as if it were UTC, the time on the wall is the offset away.
  __time64_t as_utc = _mkgmtime64(&local);
  if (as_utc == -1) return 0;
  *offset = (int64_t)(as_utc - at);
  if (name) {
    size_t len = 0;
    name[0] = 0;
    _tzset();
    _get_tzname(&len, name, size, summer);
  }
  return 1;
}

// win_getenv is a variable of the environment in memory from malloc, or
// NULL if it is not set.
static char *win_getenv(const char *name) {
  wchar_t *wide_name = win_wide_new(name);
  if (!wide_name) return NULL;
  char *out = NULL;
  wchar_t fixed[1024], *value = fixed;
  SetLastError(0);
  DWORD n = GetEnvironmentVariableW(wide_name, value, 1024);
  if (n >= 1024) {
    value = malloc((size_t)(n + 1) * sizeof *value);
    if (value) n = GetEnvironmentVariableW(wide_name, value, n + 1);
  }
  if (value && (n > 0 || GetLastError() != ERROR_ENVVAR_NOT_FOUND)) out = win_narrow_new(n > 0 ? value : L"");
  if (value != fixed) free(value);
  free(wide_name);
  return out;
}

// win_args is what the program was started with, as UTF-8. What main is
// given was put through the machine's code page and lost what that has no
// letter for.
static char **win_args(int *count) {
  int n = 0;
  wchar_t **wide = CommandLineToArgvW(GetCommandLineW(), &n);
  if (!wide) return NULL;
  char **out = calloc((size_t)n + 1, sizeof *out);
  for (int i = 0; out && i < n; i++) {
    out[i] = win_narrow_new(wide[i]);
    if (!out[i]) out[i] = _strdup("");
  }
  LocalFree(wide);
  if (out) *count = n;
  return out;
}

static UINT win_console_was;

static void win_console_restore(void) { SetConsoleOutputCP(win_console_was); }

// win_streams has the program's input and output carry bytes as they are:
// no line ending is rewritten, and a console is told that what it is
// written is UTF-8, until the program ends.
static void win_streams(void) {
  for (int fd = 0; fd <= 2; fd++) _setmode(fd, _O_BINARY);
  DWORD mode;
  if (GetConsoleMode(GetStdHandle(STD_OUTPUT_HANDLE), &mode) || GetConsoleMode(GetStdHandle(STD_ERROR_HANDLE), &mode)) {
    win_console_was = GetConsoleOutputCP();
    if (win_console_was != CP_UTF8 && SetConsoleOutputCP(CP_UTF8)) atexit(win_console_restore);
  }
  if (GetConsoleMode(GetStdHandle(STD_INPUT_HANDLE), &mode)) SetConsoleCP(CP_UTF8);
}

// ---------------------------------------------------------------------------
// Fiber stacks
// ---------------------------------------------------------------------------

// A thread keeps the bounds of the stack it is on where the system reads
// them, to grow the stack and to find its way back up it, so a fiber's go
// with it from thread to thread: see ard_switch.
//
// Only the top of a stack is usable to begin with. Below that is a page
// which, when touched, has the system make the next part usable and move
// how far down the thread says its stack goes. A stack keeps that at its
// top, in a note, for the fiber that is given the stack next: it is read
// from the thread when a fiber ends and written into the frame the next
// one starts from.
#define WIN_STACK_COMMIT ((size_t)1 << 16)
#define WIN_STACK_NOTE 16

// win_stack_make sets aside the room for a stack and makes the top of it
// usable. It returns the lowest address of the room, or NULL.
static uint8_t *win_stack_make(size_t size) {
  SYSTEM_INFO system;
  GetSystemInfo(&system);
  size_t page = system.dwPageSize;
  uint8_t *region = VirtualAlloc(NULL, size, MEM_RESERVE, PAGE_READWRITE);
  if (!region) return NULL;
  uint8_t *top = region + size;
  if (!VirtualAlloc(top - WIN_STACK_COMMIT, WIN_STACK_COMMIT, MEM_COMMIT, PAGE_READWRITE) ||
      !VirtualAlloc(top - WIN_STACK_COMMIT - page, page, MEM_COMMIT, PAGE_READWRITE | PAGE_GUARD)) {
    VirtualFree(region, 0, MEM_RELEASE);
    return NULL;
  }
  *(void **)(top - WIN_STACK_NOTE) = top - WIN_STACK_COMMIT;
  return region;
}

// win_stack_limit is how far down a stack is usable, from its top.
static void *win_stack_limit(void *top) { return *(void **)((uint8_t *)top - WIN_STACK_NOTE); }

// win_stack_retire notes how far down the stack the calling fiber is on
// has become usable, before the fiber gives the stack up.
static void win_stack_retire(void *top) {
  *(void **)((uint8_t *)top - WIN_STACK_NOTE) = ((NT_TIB *)NtCurrentTeb())->StackLimit;
}

// ---------------------------------------------------------------------------
// Sockets
// ---------------------------------------------------------------------------

// A socket is named by a number that fits an int on every Windows there
// is: the system keeps its handles below 2^24. Each call leaves its error
// in errno, as the same call does everywhere else.
static int win_sock_failed(void) {
  errno = win_errno((DWORD)WSAGetLastError());
  return -1;
}

static int win_socket(int family, int kind, int protocol) {
  SOCKET s = WSASocketW(family, kind, protocol, NULL, 0, WSA_FLAG_OVERLAPPED | WSA_FLAG_NO_HANDLE_INHERIT);
  return s == INVALID_SOCKET ? win_sock_failed() : (int)s;
}

static int win_accept(int fd, struct sockaddr *from, socklen_t *size) {
  SOCKET s = accept((SOCKET)fd, from, size);
  if (s == INVALID_SOCKET) return win_sock_failed();
  SetHandleInformation((HANDLE)s, HANDLE_FLAG_INHERIT, 0);
  return (int)s;
}

static int win_connect(int fd, const struct sockaddr *to, socklen_t size) {
  if (connect((SOCKET)fd, to, size) == 0) return 0;
  win_sock_failed();
  // What every other system says of a connection that is being made.
  if (errno == EAGAIN) errno = EINPROGRESS;
  return -1;
}

static int win_bind(int fd, const struct sockaddr *at, socklen_t size) {
  return bind((SOCKET)fd, at, size) == 0 ? 0 : win_sock_failed();
}

static int win_listen(int fd, int waiting) { return listen((SOCKET)fd, waiting) == 0 ? 0 : win_sock_failed(); }

static ssize_t win_recv(int fd, void *data, size_t len, int flags) {
  int n = recv((SOCKET)fd, data, (int)(len > WIN_IO_MAX ? WIN_IO_MAX : len), flags);
  return n == SOCKET_ERROR ? win_sock_failed() : n;
}

static ssize_t win_send(int fd, const void *data, size_t len, int flags) {
  int n = send((SOCKET)fd, data, (int)(len > WIN_IO_MAX ? WIN_IO_MAX : len), flags);
  return n == SOCKET_ERROR ? win_sock_failed() : n;
}

static ssize_t win_recvfrom(int fd, void *data, size_t len, int flags, struct sockaddr *from, socklen_t *size) {
  int room = (int)(len > WIN_IO_MAX ? WIN_IO_MAX : len);
  int n = recvfrom((SOCKET)fd, data, room, flags, from, size);
  // A datagram longer than the room for it is cut to fit, which the
  // system calls an error and no other does.
  if (n == SOCKET_ERROR && WSAGetLastError() == WSAEMSGSIZE) return room;
  return n == SOCKET_ERROR ? win_sock_failed() : n;
}

static ssize_t win_sendto(int fd, const void *data, size_t len, int flags, const struct sockaddr *to, socklen_t size) {
  int n = sendto((SOCKET)fd, data, (int)(len > WIN_IO_MAX ? WIN_IO_MAX : len), flags, to, size);
  return n == SOCKET_ERROR ? win_sock_failed() : n;
}

static int win_getsockopt(int fd, int level, int name, void *value, socklen_t *size) {
  if (getsockopt((SOCKET)fd, level, name, value, size) != 0) return win_sock_failed();
  // The error a socket is left with is one of the system's.
  if (level == SOL_SOCKET && name == SO_ERROR && *size >= (socklen_t)sizeof(int)) {
    int *code = value;
    if (*code) *code = win_errno((DWORD)*code);
  }
  return 0;
}

static int win_setsockopt(int fd, int level, int name, const void *value, socklen_t size) {
  return setsockopt((SOCKET)fd, level, name, value, size) == 0 ? 0 : win_sock_failed();
}

static int win_getpeername(int fd, struct sockaddr *out, socklen_t *size) {
  return getpeername((SOCKET)fd, out, size) == 0 ? 0 : win_sock_failed();
}

static int win_getsockname(int fd, struct sockaddr *out, socklen_t *size) {
  return getsockname((SOCKET)fd, out, size) == 0 ? 0 : win_sock_failed();
}

#define socket(family, kind, protocol) win_socket(family, kind, protocol)
#define accept(fd, from, size) win_accept(fd, from, size)
#define connect(fd, to, size) win_connect(fd, to, size)
#define bind(fd, at, size) win_bind(fd, at, size)
#define listen(fd, waiting) win_listen(fd, waiting)
#define recv(fd, data, len, flags) win_recv(fd, data, len, flags)
#define send(fd, data, len, flags) win_send(fd, data, len, flags)
#define recvfrom(fd, data, len, flags, from, size) win_recvfrom(fd, data, len, flags, from, size)
#define sendto(fd, data, len, flags, to, size) win_sendto(fd, data, len, flags, to, size)
#define getsockopt(fd, level, name, value, size) win_getsockopt(fd, level, name, value, size)
#define setsockopt(fd, level, name, value, size) win_setsockopt(fd, level, name, value, size)
#define getpeername(fd, out, size) win_getpeername(fd, out, size)
#define getsockname(fd, out, size) win_getsockname(fd, out, size)

// The system's sockets have to be asked for before the first is made.
static int win_sockets_start(void) {
  static pthread_mutex_t lock = PTHREAD_MUTEX_INITIALIZER;
  static int started;
  int err = 0;
  pthread_mutex_lock(&lock);
  if (!started) {
    WSADATA data;
    err = WSAStartup(MAKEWORD(2, 2), &data);
    if (err) err = win_errno((DWORD)err);
    else started = 1;
  }
  pthread_mutex_unlock(&lock);
  return err;
}

#ifndef SIO_UDP_CONNRESET
#define SIO_UDP_CONNRESET _WSAIOW(IOC_VENDOR, 12)
#endif

// win_sock_prepare has a socket for datagrams go on taking them after one
// it sent could not be delivered, which the system would otherwise report
// as an error of the next one read.
static void win_sock_prepare(int fd) {
  BOOL report = FALSE;
  DWORD got = 0;
  WSAIoctl((SOCKET)fd, SIO_UDP_CONNRESET, &report, sizeof report, NULL, 0, &got, NULL, NULL);
}

// ---------------------------------------------------------------------------
// Programs
// ---------------------------------------------------------------------------

// win_quote adds one argument to a command line, written so that the
// program started reads back the argument it was given. `out` is NULL to
// find out how long that is. It returns the length.
static size_t win_quote(const wchar_t *arg, wchar_t *out) {
  size_t n = 0;
#define PUT(c) \
  do { \
    if (out) out[n] = (c); \
    n++; \
  } while (0)
  int plain = *arg != 0;
  for (const wchar_t *c = arg; *c && plain; c++) plain = *c != L' ' && *c != L'\t' && *c != L'"' && *c != L'\n' && *c != L'\v';
  if (plain) {
    for (; *arg; arg++) PUT(*arg);
    return n;
  }
  PUT(L'"');
  for (;;) {
    size_t slashes = 0;
    while (*arg == L'\\') {
      arg++;
      slashes++;
    }
    if (*arg == 0) {
      // Before the quote that ends the argument, each stands for itself
      // only when doubled.
      for (size_t i = 0; i < slashes * 2; i++) PUT(L'\\');
      break;
    }
    if (*arg == L'"') {
      for (size_t i = 0; i < slashes * 2 + 1; i++) PUT(L'\\');
    } else {
      for (size_t i = 0; i < slashes; i++) PUT(L'\\');
    }
    PUT(*arg);
    arg++;
  }
  PUT(L'"');
#undef PUT
  return n;
}

// win_command_line is the arguments as the one line the system starts a
// program with, in memory from malloc. *err is set when it is NULL.
static wchar_t *win_command_line(char **argv, int *err) {
  int count = 0;
  while (argv[count]) count++;
  wchar_t **wide = calloc((size_t)count + 1, sizeof *wide);
  wchar_t *line = NULL;
  size_t len = 0;
  *err = wide ? 0 : ENOMEM;
  for (int i = 0; i < count && !*err; i++) {
    wide[i] = win_wide_new(argv[i]);
    if (!wide[i]) *err = EINVAL;
    else len += win_quote(wide[i], NULL) + 1;
  }
  if (!*err && !(line = malloc((len + 1) * sizeof *line))) *err = ENOMEM;
  if (line) {
    size_t at = 0;
    for (int i = 0; i < count; i++) {
      if (i > 0) line[at++] = L' ';
      at += win_quote(wide[i], line + at);
    }
    line[at] = 0;
  }
  for (int i = 0; wide && i < count; i++) free(wide[i]);
  free(wide);
  return line;
}

// A file of commands is run by the system's shell, which reads a command
// line by rules of its own that nothing written here can meet for every
// argument. A program that wants one runs the shell and says how.
static int win_is_script(const char *program) {
  size_t len = strlen(program);
  // The system leaves out the spaces and full stops a name ends with, so
  // a name that ends with them names the file without them.
  while (len > 0 && (program[len - 1] == ' ' || program[len - 1] == '.')) len--;
  if (len < 4) return 0;
  const char *end = program + len - 4;
  return _strnicmp(end, ".bat", 4) == 0 || _strnicmp(end, ".cmd", 4) == 0;
}

// win_spawn starts a program with a pipe to each of its input, output and
// error output, and leaves this program's ends of them in `ends`, as files
// of the C library. Without `with_input` the program reads nothing and
// ends[0] is -1. The program is left in *process. It returns 0 or the
// error.
//
// The started program is given the three ends that are its own and no
// other handle of this program's, whatever else is open here.
static int win_spawn(char **argv, HANDLE *process, int ends[3], int with_input) {
  HANDLE theirs[3] = {NULL, NULL, NULL}, ours[3] = {NULL, NULL, NULL};
  int err = 0;
  ends[0] = ends[1] = ends[2] = -1;
  *process = NULL;
  if (win_is_script(argv[0])) return ENOEXEC;
  wchar_t *line = win_command_line(argv, &err);
  if (!line) return err;
  SECURITY_ATTRIBUTES inherited = {sizeof inherited, NULL, TRUE};
  for (int i = 0; i < 3 && !err; i++) {
    if (i == 0 && !with_input) {
      theirs[0] = CreateFileW(L"NUL", GENERIC_READ, FILE_SHARE_READ | FILE_SHARE_WRITE, &inherited, OPEN_EXISTING, 0, NULL);
      if (theirs[0] == INVALID_HANDLE_VALUE) {
        theirs[0] = NULL;
        err = win_last();
      }
      continue;
    }
    HANDLE reads, writes;
    if (!CreatePipe(&reads, &writes, &inherited, 65536)) {
      err = win_last();
      break;
    }
    theirs[i] = i == 0 ? reads : writes;
    ours[i] = i == 0 ? writes : reads;
    SetHandleInformation(ours[i], HANDLE_FLAG_INHERIT, 0);
  }
  LPPROC_THREAD_ATTRIBUTE_LIST given = NULL;
  SIZE_T size = 0;
  if (!err) {
    InitializeProcThreadAttributeList(NULL, 1, 0, &size);
    given = malloc(size);
    if (!given) err = ENOMEM;
    else if (!InitializeProcThreadAttributeList(given, 1, 0, &size)) {
      err = win_last();
      free(given);
      given = NULL;
    }
  }
  if (!err && !UpdateProcThreadAttribute(given, 0, PROC_THREAD_ATTRIBUTE_HANDLE_LIST, theirs, sizeof theirs, NULL, NULL))
    err = win_last();
  if (!err) {
    STARTUPINFOEXW start;
    memset(&start, 0, sizeof start);
    start.StartupInfo.cb = sizeof start;
    start.StartupInfo.dwFlags = STARTF_USESTDHANDLES;
    start.StartupInfo.hStdInput = theirs[0];
    start.StartupInfo.hStdOutput = theirs[1];
    start.StartupInfo.hStdError = theirs[2];
    start.lpAttributeList = given;
    PROCESS_INFORMATION made;
    if (CreateProcessW(NULL, line, NULL, NULL, TRUE, EXTENDED_STARTUPINFO_PRESENT | CREATE_UNICODE_ENVIRONMENT, NULL, NULL,
                       &start.StartupInfo, &made)) {
      CloseHandle(made.hThread);
      *process = made.hProcess;
    } else {
      err = win_last();
    }
  }
  if (given) {
    DeleteProcThreadAttributeList(given);
    free(given);
  }
  free(line);
  for (int i = 0; i < 3; i++) {
    if (theirs[i]) CloseHandle(theirs[i]);
    if (!ours[i]) continue;
    if (!err) {
      ends[i] = _open_osfhandle((intptr_t)ours[i], _O_BINARY | _O_NOINHERIT | (i == 0 ? 0 : _O_RDONLY));
      if (ends[i] >= 0) continue;
      err = EMFILE;
    }
    CloseHandle(ours[i]);
  }
  if (err) {
    for (int i = 0; i < 3; i++) {
      if (ends[i] >= 0) _close(ends[i]);
      ends[i] = -1;
    }
    if (*process) {
      TerminateProcess(*process, 1);
      CloseHandle(*process);
      *process = NULL;
    }
  }
  return err;
}

// win_await waits for a program to end. It returns 0 or the error.
static int win_await(HANDLE process) {
  return WaitForSingleObject(process, INFINITE) == WAIT_OBJECT_0 ? 0 : win_last();
}

// win_reap waits for a program to end, says what it ended with, and lets
// go of it. It returns 0 or the error.
static int win_reap(HANDLE process, int64_t *status) {
  int err = win_await(process);
  DWORD code = 0;
  if (!err && !GetExitCodeProcess(process, &code)) err = win_last();
  CloseHandle(process);
  *status = (int64_t)code;
  return err;
}

#ifndef SIGKILL
#define SIGKILL 9
#endif
#ifndef SIGSTOP
#define SIGSTOP 19
#endif

// The system has no signals to send a program. It can end one, which is
// what the two signals that ask for that do here, and the program ends
// with the status a shell would give it for the signal.
static int win_signal(HANDLE process, int number) {
  if (number != SIGKILL && number != SIGTERM) return ENOSYS;
  if (TerminateProcess(process, (UINT)(128 + number))) return 0;
  // A program that has ended already is past caring.
  DWORD why = GetLastError();
  return WaitForSingleObject(process, 0) == WAIT_OBJECT_0 ? 0 : win_errno(why);
}

#endif
