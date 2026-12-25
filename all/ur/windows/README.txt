ur, the URnetwork sidecar, for Windows

This zip holds:

  ur.exe                 the ur command
  git-remote-ur.exe      a copy of ur.exe, which git runs for ur:// remotes
  git-credential-ur.exe  a copy of ur.exe, which git asks for the password of a
                         repository that ur serves on this computer
  ur-engine.exe          the local model engine, which ur starts in an
                         AppContainer (x64 only: Windows on Arm gets remote
                         models only)
  ur-go-tool.exe         the Go compiler, which ur starts to build the Go apps
                         of your network
  ur-go-library.zip      Go's standard library, which it builds them with
  LICENSE                the Mozilla Public License 2.0, which ur is under
  NOTICE                 the notices of the code ur includes

To install, put the .exe files in

  %LOCALAPPDATA%\Programs\URnetwork\

and add that folder to your PATH, so that you and git can run them:

  1. Open Settings, search for "environment variables", and choose
     "Edit environment variables for your account".
  2. Select Path, choose Edit, then New, and enter
     %LOCALAPPDATA%\Programs\URnetwork
  3. Open a new terminal and run: ur --version

Keep git-remote-ur.exe and git-credential-ur.exe beside ur.exe: git finds them
on PATH by their names, and ur acts as the helper when it runs under that name.
Keep ur-engine.exe beside ur.exe too: ur looks for it there to run local models.
The same goes for ur-go-tool.exe and ur-go-library.zip, which build Go apps.

Every .exe is signed. To check a signature, right-click the file, choose
Properties, then Digital Signatures.

On Windows ur does not replace itself. ur update --check says when a newer
release is out. To update, replace the .exe files and ur-go-library.zip with
those of its zip, from
https://github.com/urnetwork/sidecar/releases
