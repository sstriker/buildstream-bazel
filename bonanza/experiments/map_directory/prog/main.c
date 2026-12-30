#include <stdio.h>

#include "table.h"

int main(void) {
    printf("%d\n", lookup("one") + lookup("two") + lookup("three"));
}
