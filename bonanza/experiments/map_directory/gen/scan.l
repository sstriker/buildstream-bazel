%option nounput noinput
%%
[a-z]+=[0-9]+	return 1;
[ \t\n]+	;
.	return 2;
%%
const char *entry(void) { return yytext; }
