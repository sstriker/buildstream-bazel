FROM ubuntu:24.04 AS build
RUN apt-get update \
    && apt-get install -y --no-install-recommends cmake g++ make \
    && rm -rf /var/lib/apt/lists/*
WORKDIR /src
COPY . .
RUN cmake -S . -B build -DCMAKE_BUILD_TYPE=Release
RUN cmake --build build -j$(nproc) && cmake --install build --prefix /out

FROM ubuntu:24.04
RUN apt-get update && apt-get install -y --no-install-recommends libstdc++6 && rm -rf /var/lib/apt/lists/*
COPY --from=build /out/ /usr/local/
RUN echo "greeter:x:1000:1000::/:/bin/false" >> /etc/passwd
ENV GREETING_STYLE=plain
USER greeter
ENTRYPOINT ["greet"]
CMD ["container"]
