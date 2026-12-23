// starter.c: the executable "Zettel Emacs.app" opens with.
//
// macOS opens an app with no arguments, and Emacs takes its init directory only
// as one (--init-directory), so an Emacs opened from the Dock ran whatever stands
// in ~/.config/emacs. This program is the bundle's CFBundleExecutable instead:
// it hands over to bin/zettel-emacs of the checkout Zettel was installed from,
// which starts the bundle's own Emacs on Zettel's init directory. It replaces itself at
// each step (execv), so the process macOS opened is the Emacs it shows.
//
// Contents/Resources/zettel-home, which the installer writes, names the home
// this app belongs to: an app macOS opens has no environment to read it from.
// The home's `checkout` link names the checkout.
#include <limits.h>
#include <mach-o/dyld.h>
#include <stdarg.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>

// refuse says why Emacs did not start, on stderr and in an alert, and exits.
static void refuse(const char *format, ...) __attribute__((noreturn, format(printf, 1, 2)));
static void refuse(const char *format, ...) {
  char why[2 * PATH_MAX];
  va_list args;
  va_start(args, format);
  vsnprintf(why, sizeof why, format, args);
  va_end(args);
  fprintf(stderr, "Zettel Emacs: %s\n", why);
  fflush(stderr);
  if (getenv("ZETTEL_STARTER_NO_ALERT") == NULL) {
    execl("/usr/bin/osascript", "osascript", "-e", "on run argv", "-e",
          "display alert \"Zettel Emacs did not start\" message (item 1 of argv) as critical", "-e",
          "end run", why, (char *)NULL);
    perror("Zettel Emacs: osascript");
  }
  exit(1);
}

// join writes DIR/NAME to OUT, which holds PATH_MAX bytes.
static void join(char *out, const char *dir, const char *name) {
  if (snprintf(out, PATH_MAX, "%s/%s", dir, name) >= PATH_MAX) refuse("the path %s/%s is too long", dir, name);
}

int main(int argc, char **argv) {
  char asked[PATH_MAX], self[PATH_MAX], path[PATH_MAX], home[PATH_MAX], emacs[PATH_MAX];
  uint32_t size = sizeof asked;
  if (_NSGetExecutablePath(asked, &size) != 0 || realpath(asked, self) == NULL)
    refuse("the app's own path cannot be read");
  char *name = strrchr(self, '/');
  *name = '\0';  // self is now Contents/MacOS
  join(emacs, self, "Emacs");

  join(path, self, "../Resources/zettel-home");
  FILE *file = fopen(path, "r");
  if (file == NULL || fgets(home, sizeof home, file) == NULL)
    refuse("%s does not name Zettel's home; install Zettel again", path);
  fclose(file);
  home[strcspn(home, "\n")] = '\0';

  join(path, home, "checkout/bin/zettel-emacs");
  if (access(path, X_OK) != 0)
    refuse("%s is not there, so the checkout Zettel was installed from has moved; install Zettel again from where it is now", path);
  if (setenv("ZETTEL_HOME", home, 1) != 0 || setenv("ZETTEL_EMACS_PROGRAM", emacs, 1) != 0)
    refuse("the environment cannot be set");

  (void)argc;
  argv[0] = path;
  execv(path, argv);
  refuse("%s cannot be run", path);
}
