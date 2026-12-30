struct entry { const char *name; int value; };
extern const struct entry table[];
int lookup(const char *name);
