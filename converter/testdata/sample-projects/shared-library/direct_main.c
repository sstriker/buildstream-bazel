/* direct_app: links the SHARED foo directly, and the STATIC base that's in foo as well */
int base(void);
int foo(void);
int main(void) { return foo() == 42 && base() == 42 ? 0 : 1; }
