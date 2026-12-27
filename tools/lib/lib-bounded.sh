#!/usr/bin/env bash
# lib-bounded.sh — a command that may not run past a bound. Sourced, never
# executed.

# bounded SECS COMMAND... — run COMMAND, killing it and every process under it
# once it has run SECS seconds, a fraction allowed. Answers COMMAND's own
# status, 127 when it cannot be run, or 124 when the bound fired. The caller
# says what ran out, and against what expected time.
#
# COMMAND STAYS IN ITS CALLER'S PROCESS GROUP, so a test runner that kills a
# unit's group kills it too. The bound therefore kills the tree under COMMAND
# rather than a group: it stops each process before listing its children, and a
# stopped process cannot fork, so the walk ends with none left out; then it
# kills every one. A child whose own parent ended before the walk is no longer
# under COMMAND and is not found.
#
# A TERM, INT or HUP sent to the watcher ends the tree the same way, so COMMAND
# never runs on with no bound. THE WATCHER THEN DIES OF THAT SIGNAL, which a
# shell reads as 128 and its number: a script stops on Ctrl-C only when the
# command it waited for died of INT, and goes on past one that exits 130. The four
# signals wait while COMMAND is started, so none arrives before its handler.
bounded() {
    perl -e '
        use strict; use Time::HiRes qw(alarm); use POSIX qw(:signal_h);
        my $secs = shift @ARGV;
        my %ends = (TERM => SIGTERM, INT => SIGINT, HUP => SIGHUP);
        my ($held, $before) = (POSIX::SigSet->new(SIGALRM, values %ends), POSIX::SigSet->new);
        sigprocmask(SIG_BLOCK, $held, $before) or die "bounded: sigprocmask: $!\n";
        my $pid = fork() // die "bounded: fork: $!\n";
        if ($pid == 0) {
            sigprocmask(SIG_SETMASK, $before);
            exec { $ARGV[0] } @ARGV or do { print STDERR "bounded: cannot run $ARGV[0]: $!\n"; POSIX::_exit(127) };
        }
        sub end_tree {
            my (@all, @frontier);
            @frontier = ($pid);
            while (@frontier) {
                my @next;
                for my $p (@frontier) {
                    kill("STOP", $p) or next;
                    push @all, $p;
                    my $children = `pgrep -P $p`;
                    # 0 found some, 1 found none; anything else is no answer.
                    print STDERR "bounded: pgrep could not list what $p started (status $?), so some of it may still run\n"
                        if $? != 0 && $? != 1 << 8;
                    push @next, split(" ", $children // "");
                }
                @frontier = @next;
            }
            kill("KILL", @all);
            waitpid($pid, 0);
        }
        $SIG{ALRM} = sub { end_tree(); exit 124 };
        for my $name (keys %ends) {
            # One the caller has ignored stays ignored, as for any command.
            next if ($SIG{$name} // "") eq "IGNORE";
            # The exit is for a caller that blocks the signal, which then waits.
            $SIG{$name} = sub { end_tree(); $SIG{$name} = "DEFAULT"; kill($name, $$); exit 128 + $ends{$name} };
        }
        sigprocmask(SIG_SETMASK, $before);
        alarm $secs;
        waitpid($pid, 0);
        alarm 0;
        exit(($? & 127) ? 128 + ($? & 127) : $? >> 8);
    ' "$@"
}
