ur, the URnetwork sidecar, for Windows

This zip holds:

  ur.exe                 the ur command, with the Go compiler that builds the
                         Go apps of your network
  git-remote-ur.exe      a copy of ur.exe, which git runs for ur:// remotes
  git-credential-ur.exe  a copy of ur.exe, which git asks for the password of a
                         repository that ur serves on this computer
  ur-engine.exe          the local model engine, which ur starts in an
                         AppContainer
  litert-lm.dll          the library that ur-engine runs a model with
  ur-tun-helper.exe      the small program that opens the tunnel of ur tun. ur
                         asks before it installs it, and Windows does too
  wintun.dll             the driver of that tunnel, by WireGuard LLC
  wintun-license.txt     its license
  LICENSE                the Mozilla Public License 2.0, which ur is under
  NOTICE                 the notices of the code ur includes

To install, put the .exe and .dll files in

  %LOCALAPPDATA%\Programs\URnetwork\

and add that folder to your PATH, so that you and git can run them:

  1. Open Settings, search for "environment variables", and choose
     "Edit environment variables for your account".
  2. Select Path, choose Edit, then New, and enter
     %LOCALAPPDATA%\Programs\URnetwork
  3. Open a new terminal and run: ur --version

Keep git-remote-ur.exe and git-credential-ur.exe beside ur.exe: git finds them
on PATH by their names, and ur acts as the helper when it runs under that name.
Keep ur-engine.exe and litert-lm.dll beside ur.exe too: ur looks for them there
to run local models. ur-engine.exe loads only the library of its own release.
So it does for ur-tun-helper.exe and wintun.dll, when you first run ur tun.

Every .exe and .dll is signed. To check a signature, right-click the file, choose
Properties, then Digital Signatures.

On Windows ur does not replace itself. ur update --check says when a newer
release is out. To update, replace the files with those of its zip,
from
https://github.com/urnetwork/sidecar/releases
