#include <stdio.h>
#include <string.h>

/* Reads a name from the socket and writes a greeting for it. */
int greet(FILE *in, FILE *out) {
    char line[256];
    char name[16];

    if (!fgets(line, sizeof line, in))
        return -1;
    strcpy(name, line);
    fprintf(out, "hello %s", name);
    return 0;
}
