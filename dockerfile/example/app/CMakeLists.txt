cmake_minimum_required(VERSION 3.20)
project(greeter VERSION 1.2.0 LANGUAGES CXX)

set(CMAKE_CXX_STANDARD 17)
configure_file(src/version.h.in version.h)

add_library(greeting STATIC src/greeting.cc src/names.cc)
target_include_directories(greeting PUBLIC include PRIVATE ${CMAKE_CURRENT_BINARY_DIR})

add_executable(greet src/main.cc)
target_link_libraries(greet PRIVATE greeting)

install(TARGETS greet RUNTIME DESTINATION bin)
install(FILES motd.txt DESTINATION share/greeter)
