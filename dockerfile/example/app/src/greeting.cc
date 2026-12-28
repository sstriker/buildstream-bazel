#include "greeting.h"

#include "version.h"

std::string Greeting(const std::string& name) {
  return "Hello, " + name + ", from greeter " GREETER_VERSION;
}
