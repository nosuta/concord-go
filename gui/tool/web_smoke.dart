// Headless Web smoke for the Concord GUI.
//
// Serves a built web/ directory with the cross-origin isolation headers the app
// needs (COOP/COEP for OPFS + the SharedArrayBuffer ring), loads it in headless
// Chrome through ChromeDriver, and fails if the browser console reports a fatal
// condition (an uncaught exception, a godash worker death, a Go panic/trap) or
// if the Flutter view never renders.
//
// It is the automated replacement for manually reloading the release build and
// watching the console, and it runs against the real production build
// (`godash web build`: TinyGo worker + dart2wasm), which the integration_test
// harness cannot drive (`flutter drive --release --wasm` fails at boot).
//
// Prerequisites: ChromeDriver listening on --chromedriver.
//
// Usage:
//   dart run tool/web_smoke.dart \
//     [--dir build/web] [--port 8080] \
//     [--chromedriver http://127.0.0.1:4444] [--seconds 25] [--path /]
//
// Exit code 0 = the app rendered and the console stayed clean; 1 = failure.
import 'dart:async';
import 'dart:convert';
import 'dart:io';

/// Console substrings that mean the app is broken (worker death, uncaught
/// throw, Go panic/trap). Benign severe noise (relay WebSocket failures, CORS
/// avatar fetches, 404s) is deliberately not listed.
const List<String> _fatalPatterns = <String>[
  '__godash_worker_fatal__',
  'go-exited',
  'Uncaught',
  'RuntimeError: unreachable',
  'panic:',
];

const Map<String, String> _mime = <String, String>{
  '.wasm': 'application/wasm',
  '.mjs': 'text/javascript',
  '.js': 'text/javascript',
  '.json': 'application/json',
  '.html': 'text/html',
  '.css': 'text/css',
  '.png': 'image/png',
  '.jpg': 'image/jpeg',
  '.svg': 'image/svg+xml',
  '.ico': 'image/x-icon',
  '.ttf': 'font/ttf',
  '.otf': 'font/otf',
  '.woff': 'font/woff',
  '.woff2': 'font/woff2',
  '.map': 'application/json',
};

Future<void> main(List<String> argv) async {
  final args = _parseArgs(argv);
  final dir = Directory(args['dir'] ?? 'build/web').absolute;
  final port = int.parse(args['port'] ?? '8080');
  final driverUrl = args['chromedriver'] ?? 'http://127.0.0.1:4444';
  final seconds = int.parse(args['seconds'] ?? '25');
  final path = args['path'] ?? '/';
  final dumpLogs = args.containsKey('dump-logs');

  if (!dir.existsSync()) {
    stderr.writeln('web_smoke: ${dir.path} does not exist — build first '
        '(godash web build)');
    exit(2);
  }

  final server = await _serve(dir, port);
  stdout.writeln('web_smoke: serving ${dir.path} at http://127.0.0.1:$port');
  final driver = _ChromeDriver(driverUrl);
  String? session;
  try {
    session = await driver.createSession();
    stdout.writeln('web_smoke: chrome session $session');
    await driver.navigate(session, 'http://127.0.0.1:$port$path');

    final fatal = <String>[];
    final allSevere = <String>[];
    var rendered = false;
    var unresponsive = 0;
    final deadline = DateTime.now().add(Duration(seconds: seconds));
    while (DateTime.now().isBefore(deadline)) {
      await Future<void>.delayed(const Duration(seconds: 1));
      final severe = await driver.consoleLogs(session);
      allSevere.addAll(severe);
      _collect(severe, fatal);
      final probe = await driver.probe(session);
      if (probe == null) {
        // The main thread did not answer a trivial script within the timeout:
        // the UI is frozen (a Dart loop or a starved main thread).
        unresponsive++;
        if (unresponsive >= 3 && !fatal.any((l) => l.contains('unresponsive'))) {
          fatal.add('main thread unresponsive (UI freeze)');
        }
      } else {
        unresponsive = 0;
        if (probe) rendered = true;
      }
    }
    final tail = await driver.consoleLogs(session);
    allSevere.addAll(tail);
    _collect(tail, fatal);

    if (dumpLogs) {
      stdout.writeln('web_smoke: ${allSevere.length} SEVERE console line(s):');
      for (final line in allSevere.take(40)) {
        stdout.writeln('  ${line.split('\n').first}');
      }
    }

    if (fatal.isNotEmpty) {
      stderr.writeln('web_smoke: FAIL — fatal console output:');
      for (final line in fatal.take(20)) {
        stderr.writeln('  $line');
      }
      exitCode = 1;
    } else if (!rendered) {
      stderr.writeln('web_smoke: FAIL — the Flutter view never rendered');
      exitCode = 1;
    } else {
      stdout.writeln('web_smoke: OK — app rendered, no fatal console output');
    }
  } finally {
    if (session != null) await driver.deleteSession(session);
    await server.close(force: true);
  }
}

void _collect(List<String> severe, List<String> fatal) {
  for (final line in severe) {
    if (_fatalPatterns.any(line.contains)) fatal.add(line);
  }
}

Map<String, String> _parseArgs(List<String> argv) {
  final out = <String, String>{};
  for (var i = 0; i < argv.length; i++) {
    final a = argv[i];
    if (a.startsWith('--')) {
      final key = a.substring(2);
      final eq = key.indexOf('=');
      if (eq >= 0) {
        out[key.substring(0, eq)] = key.substring(eq + 1);
      } else if (i + 1 < argv.length && !argv[i + 1].startsWith('--')) {
        out[key] = argv[++i];
      } else {
        out[key] = 'true';
      }
    }
  }
  return out;
}

/// _serve starts a static server over [dir] with the COOP/COEP headers and the
/// wasm/JS MIME types the app needs.
Future<HttpServer> _serve(Directory dir, int port) async {
  final root = dir.resolveSymbolicLinksSync();
  final server = await HttpServer.bind(InternetAddress.loopbackIPv4, port);
  server.listen((request) async {
    final encoded = request.uri.pathSegments.isEmpty
        ? 'index.html'
        : request.uri.pathSegments.join('/');
    var rel = Uri.decodeComponent(encoded);
    if (rel.endsWith('/')) rel += 'index.html';
    final file = File('$root/$rel');
    final resolved = file.absolute.path;
    if (!resolved.startsWith(root) || !file.existsSync()) {
      request.response.statusCode = HttpStatus.notFound;
      await request.response.close();
      return;
    }
    final ext = rel.contains('.') ? rel.substring(rel.lastIndexOf('.')) : '';
    final response = request.response;
    response.headers
      ..set('Cross-Origin-Opener-Policy', 'same-origin')
      ..set('Cross-Origin-Embedder-Policy', 'require-corp')
      ..set('Cache-Control', 'no-store')
      ..contentType = ContentType.parse(_mime[ext] ?? 'application/octet-stream');
    await response.addStream(file.openRead());
    await response.close();
  });
  return server;
}

class _ChromeDriver {
  _ChromeDriver(this.base);
  final String base;

  final HttpClient _http = HttpClient();

  Future<dynamic> _send(String method, String path, [Object? body]) async {
    final req = await _http.openUrl(method, Uri.parse('$base$path'));
    if (body != null) {
      final bytes = utf8.encode(jsonEncode(body));
      req.headers.contentType = ContentType.json;
      req.headers.contentLength = bytes.length;
      req.add(bytes);
    }
    final resp = await req.close();
    final text = await resp.transform(utf8.decoder).join();
    if (text.isEmpty) return null;
    final decoded = jsonDecode(text);
    if (resp.statusCode >= 400) {
      throw HttpException('ChromeDriver $method $path -> ${resp.statusCode}: '
          '$text');
    }
    // W3C responses wrap the payload in "value".
    if (decoded is Map && decoded.containsKey('value')) return decoded['value'];
    return decoded;
  }

  Future<String> createSession() async {
    final value = await _send('POST', '/session', {
      'capabilities': {
        'alwaysMatch': {
          'browserName': 'chrome',
          'goog:chromeOptions': {
            'args': [
              '--headless=new',
              '--no-sandbox',
              '--disable-gpu',
              '--disable-dev-shm-usage',
            ],
          },
          'goog:loggingPrefs': {'browser': 'ALL'},
        },
      },
    });
    return (value['sessionId'] ?? value['value']?['sessionId']) as String;
  }

  Future<void> navigate(String session, String url) =>
      _send('POST', '/session/$session/url', {'url': url});

  /// probe runs a trivial script on the page's main thread. Returns true when
  /// the Flutter view is present, false when the page answered but has no view
  /// yet, and null when the main thread did not answer within the timeout (the
  /// UI is frozen).
  Future<bool?> probe(String session) async {
    const script =
        'return !!(document.querySelector("flutter-view") || '
        'document.querySelector("flt-glass-pane") || '
        'document.querySelector("flt-scene-host") || '
        'document.querySelector("canvas"));';
    try {
      final value = await _send('POST', '/session/$session/execute/sync', {
        'script': script,
        'args': <Object?>[],
      }).timeout(const Duration(seconds: 3));
      return value == true;
    } catch (_) {
      return null;
    }
  }

  /// consoleLogs returns the SEVERE browser console messages.
  Future<List<String>> consoleLogs(String session) async {
    final value = await _send('POST', '/session/$session/log', {
      'type': 'browser',
    });
    if (value is! List) return const <String>[];
    return <String>[
      for (final entry in value)
        if (entry is Map && entry['level'] == 'SEVERE')
          '${entry['message']}',
    ];
  }

  Future<void> deleteSession(String session) async {
    try {
      await _send('DELETE', '/session/$session');
    } catch (_) {
      // Best effort.
    }
    _http.close(force: true);
  }
}
