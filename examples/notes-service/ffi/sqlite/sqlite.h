#ifndef NOTES_SQLITE_H
#define NOTES_SQLITE_H

#include <sqlite3.h>

// sqlite3_bind_text with SQLITE_TRANSIENT, so SQLite copies the text before
// the call returns. Ard frees the C string it passes for a Str when the call
// returns, and cannot name SQLITE_TRANSIENT, a function pointer made of -1.
int notes_bind_text(sqlite3_stmt *stmt, int index, const char *text, int length);

#endif
