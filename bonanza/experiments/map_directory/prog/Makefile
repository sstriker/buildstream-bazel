prog: main.o lookup.o table.o
	$(CC) -o $@ main.o lookup.o table.o
table.c: table.txt
	gen < table.txt > $@
main.o lookup.o table.o: table.h
