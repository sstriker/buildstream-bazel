// Writes a table, given lines like name=1.
#include <stdio.h>

#include "gen.h"

int main(void) {
    printf("#include \"table.h\"\nconst struct entry table[] = {\n");
    for (int kind; (kind = yylex());) {
        if (kind == 2) return 1;
        write_entry(entry());
    }
    printf("    {0, 0},\n};\n");
}
