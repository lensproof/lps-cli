# Real Linux for lps: the Go toolchain from go.mod, a D-Bus session, gnome-keyring and secret-tool.
FROM golang:1.27.5-bookworm
RUN apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
      dbus dbus-user-session gnome-keyring libsecret-tools python3 \
    && rm -rf /var/lib/apt/lists/*
RUN useradd --create-home --shell /bin/bash tester
USER tester
ENV HOME=/home/tester GOCACHE=/home/tester/.cache/go-build GOFLAGS=-buildvcs=false
WORKDIR /src
COPY --chown=tester:tester . /src
