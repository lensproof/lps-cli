#!/usr/bin/env python3
"""Run `lps login` under a real pty and report echo and exit behaviour.

usage: pty_login.py type|ctrlc <lps-binary> <key>

The child is its own session leader with the pty slave as its controlling terminal, so
Ctrl-C (0x03) really becomes SIGINT for it. The parent keeps the slave open, so it can still
read the terminal flags after the child has exited.
"""
import fcntl
import os
import pty
import select
import sys
import termios
import time

mode, lps, typed = sys.argv[1], sys.argv[2], sys.argv[3]

master, slave = pty.openpty()
pid = os.fork()
if pid == 0:
    os.setsid()
    fcntl.ioctl(slave, termios.TIOCSCTTY, 0)
    for fd in (0, 1, 2):
        os.dup2(slave, fd)
    os.close(master)
    os.close(slave)
    os.execv(lps, [lps, "login"])


def drain(seconds):
    buf = b""
    end = time.time() + seconds
    while time.time() < end:
        r, _, _ = select.select([master], [], [], 0.2)
        if not r:
            continue
        try:
            chunk = os.read(master, 4096)
        except OSError:
            break
        if not chunk:
            break
        buf += chunk
    return buf


def echo_on():
    return bool(termios.tcgetattr(slave)[3] & termios.ECHO)


seen = b""
deadline = time.time() + 10
while b"will not be shown" not in seen and time.time() < deadline:
    seen += drain(0.3)
echo_before = echo_on()
time.sleep(0.3)
echo_during = echo_on()

if mode == "type":
    os.write(master, typed.encode())
    time.sleep(0.5)
    after_typing = drain(1.0)
    echoed = typed.encode() in after_typing or b"lps_live" in after_typing
    os.write(master, b"\r")
else:
    os.write(master, b"abc")
    time.sleep(0.3)
    after_typing = drain(0.5)
    echoed = b"abc" in after_typing
    os.write(master, b"\x03")

rest = drain(6)
_, status = os.waitpid(pid, 0)
code = os.waitstatus_to_exitcode(status)
leaked = typed.encode() in seen + after_typing + rest
print("echo_before_prompt=%s echo_during_prompt=%s typed_text_echoed=%s echo_after=%s exit=%s secret_in_output=%s"
      % (echo_before, echo_during, echoed, echo_on(), code, leaked))
print("output_tail=%r" % (rest[-400:],))
