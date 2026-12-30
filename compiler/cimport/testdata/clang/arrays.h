// Arrays of arrays keep C's order: the first length is the outer one.
typedef struct { int cells[2][3]; char rows[4][8]; double cube[2][1][3]; } grid;
int grid_at(grid g, int r, int c);
