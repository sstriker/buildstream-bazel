#include <stdio.h>
#include <string.h>

#include "gen.h"

void write_entry(const char *entry) {
    int length = strcspn(entry, "=");
    printf("    {\"%.*s\", %s},\n", length, entry, entry + length + 1);
}
