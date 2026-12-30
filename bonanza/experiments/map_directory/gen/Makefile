gen: scan.o gen.o write.o
	$(CC) -o $@ scan.o gen.o write.o -L/mnt/deps/flex/lib -lfl
scan.c: scan.l
	flex -L -o $@ scan.l
gen.o write.o: gen.h
