#include <string.h>

#include "table.h"

int lookup(const char *name) {
    for (const struct entry *e = table; e->name; e++)
        if (!strcmp(e->name, name)) return e->value;
    return 0;
}
