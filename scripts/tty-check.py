#!/usr/bin/env python3
"""Proves the hidden key prompt gives the terminal back on every way out.

Runs `lps login` in a real pseudo-terminal, waits for the prompt, then stops it with Ctrl-C,
SIGTERM or Ctrl-\\. A shell stays session leader and sleeps afterwards, because on macOS the
terminal resets when the session leader exits, which would hide a prompt that left echo off.
A control run that leaves echo off on purpose must be seen as a failure, or the check is blind.

Usage: env -u LENS_PROOF_SIGN_API_KEY LPS_API_ORIGIN=http://127.0.0.1:1 \\
         LPS_STATE_DIR="$(mktemp -d)" tty-check.py path/to/lps
The caller sets the environment, so no key is ever in reach of this script.
"""
import fcntl, os, pty, select, shlex, signal, subprocess, sys, termios, time


def run(cmd, mode):
    m, s = pty.openpty()
    name = os.ttyname(s)

    def ctty():
        os.setsid()
        fcntl.ioctl(0, termios.TIOCSCTTY, 0)

    script = ('trap ":" INT QUIT TERM; ' + " ".join(map(shlex.quote, cmd))
              + '; echo "EXIT=$?"; echo READY-TO-MEASURE; sleep 4')
    p = subprocess.Popen(["/bin/sh", "-c", script], stdin=s, stdout=s, stderr=s,
                         preexec_fn=ctty)

    def echo():
        fd = os.open(name, os.O_RDWR | os.O_NOCTTY)
        try:
            return bool(termios.tcgetattr(fd)[3] & termios.ECHO)
        finally:
            os.close(fd)

    buf, sent, during, after = b"", False, None, None
    end = time.time() + 15
    while time.time() < end:
        r, _, _ = select.select([m], [], [], 0.1)
        if r:
            try:
                buf += os.read(m, 4096)
            except OSError:
                break
        if not sent and b"will not be shown" in buf:
            time.sleep(0.3)
            during, sent = echo(), True
            if mode == "ctrl-c":
                os.write(m, b"\x03")
            elif mode == "ctrl-backslash":
                os.write(m, b"\x1c")
            elif mode == "sigterm":
                kids = subprocess.run(["pgrep", "-P", str(p.pid)], capture_output=True,
                                      text=True).stdout.split()
                for k in kids:
                    os.kill(int(k), signal.SIGTERM)
        if b"READY-TO-MEASURE" in buf:
            after = echo()
            break
    p.kill()
    p.wait()
    os.close(m)
    os.close(s)
    code = buf.split(b"EXIT=")[1].split(b"\r")[0].decode() if b"EXIT=" in buf else "?"
    return during, after, code, b"goroutine " in buf


def main():
    lps = os.path.abspath(sys.argv[1])
    ok = True

    during, after, _, _ = run(["sh", "-c", 'stty -echo; echo "will not be shown"; sleep 5'],
                              "sigterm")
    if during is not False or after is not False:
        print(f"FAIL control: a run that leaves echo off read as during={during} after={after};"
              " this check cannot see a failure here")
        return 1
    print("PASS control: the check sees echo left off")

    for mode in ("ctrl-c", "sigterm", "ctrl-backslash"):
        during, after, code, dump = run([lps, "login"], mode)
        good = during is False and after is True and code == "2" and not dump
        ok &= good
        print(f"{'PASS' if good else 'FAIL'} {mode}: echo during prompt={during},"
              f" after={after}, exit={code}, stack dump={dump}")
    return 0 if ok else 1


if __name__ == "__main__":
    sys.exit(main())
