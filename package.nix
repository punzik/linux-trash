# Package definition for trash. Build and evaluate it without flakes:
#
#   nix-build -E 'let pkgs = import <nixpkgs> {}; in pkgs.callPackage ./package.nix {}'
#
# The sources come from the origin repository of this checkout, pinned to a
# commit; the man pages and the shell completions of that commit are installed
# next to the binary.
{
  lib,
  buildGoModule,
  fetchgit,
}:

buildGoModule rec {
  pname = "trash";
  version = "0.2.0";

  src = fetchgit {
    url = "https://git.embddr.xyz/np/linux-trash.git";
    rev = "b0d0f7936797e24dc190b80fcd08f8c0b661b91e";
    hash = "sha256-y0aLgJnqYfTdREPVqsKiB+KI68mrNg8Dg2+iZPNmMZY=";
  };

  # The main package lives in src/, the repository root holds only packaging.
  subPackages = [ "src" ];

  # The program imports the standard library alone.
  vendorHash = null;

  # The test suite drives the program through the filesystem and the mount table
  # of the machine, compares it with recorded rm output through python3, and runs
  # --init/--purge cases as root. scripts/gate.sh provides that environment; the
  # build sandbox does not, and the checks fail there on the harness, not on the
  # program.
  doCheck = false;

  postInstall = ''
    # go install names the binary after its directory, src, not after the program.
    mv $out/bin/src $out/bin/trash

    install -Dm644 doc/trash.1 $out/share/man/man1/trash.1
    install -Dm644 doc/trash.1.ru $out/share/man/ru/man1/trash.1
    install -Dm644 completions/trash.bash $out/share/bash-completion/completions/trash
    install -Dm644 completions/_trash $out/share/zsh/site-functions/_trash
    install -Dm644 completions/trash.fish $out/share/fish/vendor_completions.d/trash.fish
  '';

  meta = {
    description = "rm replacement that moves files to a per-filesystem trash directory";
    homepage = "https://git.embddr.xyz/np/linux-trash";
    license = lib.licenses.gpl3Plus;
    platforms = lib.platforms.linux;
    mainProgram = "trash";
  };
}
