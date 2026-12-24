#include <iostream>
#include <zlib.h>
#include <openssl/ssl.h>
int main(){std::cout<<"hi "<<zlibVersion()<<OPENSSL_VERSION_TEXT<<"\n";}
