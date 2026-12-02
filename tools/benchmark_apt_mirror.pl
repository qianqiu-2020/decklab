#!/usr/bin/perl
# Fixture for the Ubuntu first-install benchmark. Runs with Ubuntu's perl-base.
use strict;
use warnings;
use Fcntl qw(O_CREAT O_EXCL O_NOFOLLOW O_NONBLOCK O_RDONLY O_WRONLY S_ISREG);
use IO::Socket::INET;

@ARGV == 5 or die "usage: $0 PLAN DEB_CACHE PORT_FILE RECEIPTS BITS_PER_SECOND\n";
my ($plan, $cache, $port_file, $receipt_file, $bps) = @ARGV;
$bps =~ /\A[1-9][0-9]{0,11}\z/ or die "invalid transfer rate\n";

# APT can escape '+', '~' and ':' differently when displaying and sending
# a URL. The lookup key never supplies a filesystem path.
sub normalized_escape {
    my ($hex) = @_;
    my $char = chr(hex($hex));
    return $char if $char =~ /[A-Za-z0-9._~+:-]/;
    return '%' . uc($hex);
}

sub url_key {
    my ($url) = @_;
    $url =~ s/%([a-fA-F0-9]{2})/normalized_escape($1)/eg;
    return $url;
}

sub package_file {
    my ($name, $size) = @_;
    sysopen(my $file, "$cache/$name", O_RDONLY | O_NOFOLLOW | O_NONBLOCK)
        or die "cannot open planned package $name: $!\n";
    my @status = stat $file;
    @status && S_ISREG($status[2]) && $status[7] == $size
        or die "planned package size or type differs: $name\n";
    return $file;
}

open(my $input, '<', $plan) or die "cannot open APT plan: $!\n";
my %packages;
while (<$input>) {
    next unless /^'/;
    next if /^'(?:file:|\/)/;  # The DeckLab candidate is installed from a local file.
    my ($url, $name, $size) = /^'(http:\/\/[^\s']+)'\s+(\S+)\s+([0-9]+)(?:\s|$)/;
    defined $size or die "expected HTTP dependency in apt-get --print-uris output\n";
    $name =~ /\A[A-Za-z0-9][A-Za-z0-9.+~:%_-]*\.deb\z/ or die "invalid APT cache basename\n";
    my $key = url_key($url);
    exists $packages{$key} and die "duplicate URL in APT plan\n";
    package_file($name, $size);
    $packages{$key} = [$name, $size];
}
close $input or die "reading APT plan failed: $!\n";

my $server = IO::Socket::INET->new(
    LocalAddr => '127.0.0.1', LocalPort => 0, Proto => 'tcp', Listen => 8,
) or die "cannot open loopback listener: $!\n";
sysopen(my $receipts, $receipt_file, O_WRONLY | O_CREAT | O_EXCL, 0600)
    or die "cannot create receipts: $!\n";
$receipts->autoflush(1);
sysopen(my $port, $port_file, O_WRONLY | O_CREAT | O_EXCL, 0600)
    or die "cannot create port file: $!\n";
print {$port} $server->sockport, "\n" or die "writing port failed: $!\n";
close $port or die "writing port failed: $!\n";

sub reply {
    my ($peer, $status, $length) = @_;
    print {$peer} "HTTP/1.0 $status\r\nContent-Length: $length\r\nConnection: close\r\n\r\n"
        or die "peer disconnected\n";
}

my $chunk_size = int($bps / 8 / 10) || 1;
$chunk_size = 131072 if $chunk_size > 131072;
$SIG{PIPE} = 'IGNORE';
while (my $peer = $server->accept()) {
    $peer->autoflush(1);
    local $SIG{ALRM} = sub { die "peer timed out\n" };
    my ($started, $sent) = (undef, 0);
    eval {
        alarm 5;
        my $headers = '';
        while ($headers !~ /\r?\n\r?\n/) {
            sysread($peer, my $part, 4096) or die "incomplete request\n";
            $headers .= $part;
            length($headers) <= 16384 or die "headers too large\n";
        }
        my ($method, $url) = $headers =~ /\A(\S+) (\S+) HTTP\/1\.[01]\r?\n/;
        if (!defined $method) {
            reply($peer, '400 Bad Request', 0);
        } elsif ($method ne 'GET') {
            reply($peer, '405 Method Not Allowed', 0);
        } elsif (my $entry = $packages{url_key($url)}) {
            my ($name, $size) = @$entry;
            my $file = package_file($name, $size);
            reply($peer, '200 OK', $size);
            $started = $name;
            # Serve one request at a time. Pacing every payload chunk also caps
            # the aggregate rate when APT opens connections for multiple hosts.
            while ($sent < $size) {
                my $remaining = $size - $sent;
                my $n = sysread($file, my $chunk, $remaining < $chunk_size ? $remaining : $chunk_size);
                $n or die "cannot read package\n";
                alarm 0;
                select(undef, undef, undef, 8 * $n / $bps);
                my $offset = 0;
                while ($offset < $n) {
                    alarm 5;
                    my $w = syswrite($peer, $chunk, $n - $offset, $offset);
                    $w or die "peer disconnected\n";
                    $offset += $w;
                    $sent += $w;
                }
            }
        } else {
            reply($peer, '404 Not Found', 0);
        }
    };
    alarm 0;
    if (defined $started) {
        print {$receipts} "$started $sent\n" or die "writing receipt failed: $!\n";
    }
    close $peer;
}
