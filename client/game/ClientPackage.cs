using System.Net;
using System.Security.Cryptography;
using System.Text.Json;
using Astra.Network;
using Godot;

namespace Astra.Game;

internal static class ClientPackage
{
    private const string Manifest = "astra-release.json";
    private static readonly Lazy<Task<string?>> Verified = new(() =>
    {
        var executable = OS.GetExecutablePath();
        return Task.Run(() => Verify(executable));
    });

    internal static Task<string?> Digest(CancellationToken stop) => Verified.Value.WaitAsync(stop);

    internal static string? NativeLibraryPath()
    {
        var directory = Path.GetDirectoryName(OS.GetExecutablePath())!;
        return File.Exists(Path.Combine(directory, Manifest)) ? Path.Combine(directory, "astra_native.dll") : null;
    }

    private static string? Verify(string executable)
    {
        var directory = Path.GetDirectoryName(executable)!;
        var manifest = Path.Combine(directory, Manifest);
        if (!File.Exists(manifest))
            return null;

        try
        {
            using var description = File.OpenRead(manifest);
            if (description.Length > 1_000_000)
                throw new InvalidDataException("Client release manifest exceeds its limit.");
            using var document = JsonDocument.Parse(description);
            var root = document.RootElement;
            if (root.GetProperty("format_version").GetInt32() != 1 ||
                root.GetProperty("protocol_version").GetUInt32() != GameClient.ProtocolVersion ||
                string.IsNullOrWhiteSpace(root.GetProperty("release").GetString()))
                throw new InvalidDataException("Client release manifest has an invalid contract.");

            var paths = new HashSet<string>(StringComparer.OrdinalIgnoreCase);
            foreach (var file in root.GetProperty("files").EnumerateObject())
            {
                if (file.Name.Contains('\\') || file.Name.Contains(':') ||
                    file.Name.Split('/').Any(segment => segment is "" or "." or ".."))
                    throw new InvalidDataException("Client release manifest contains an invalid file path.");
                var path = Path.Combine(directory, file.Name);
                if (!paths.Add(Path.GetFullPath(path)))
                    throw new InvalidDataException("Client release manifest repeats a file.");
                using var member = File.OpenRead(path);
                if (!string.Equals(Convert.ToHexString(SHA256.HashData(member)).ToLowerInvariant(), file.Value.GetString(), StringComparison.Ordinal))
                    throw new InvalidDataException($"Client release file does not match its manifest: {file.Name}");
            }

            foreach (var required in new[] { executable, typeof(ClientPackage).Assembly.Location,
                typeof(BackendClient).Assembly.Location, Path.Combine(directory, "astra_native.dll") })
                if (string.IsNullOrEmpty(required) || !paths.Contains(Path.GetFullPath(required)))
                    throw new InvalidDataException($"Client release omits a loaded component: {required}");

            description.Position = 0;
            return Convert.ToHexString(SHA256.HashData(description)).ToLowerInvariant();
        }
        catch (Exception error) when (error is IOException or InvalidDataException or UnauthorizedAccessException or JsonException or
            KeyNotFoundException or InvalidOperationException or ArgumentException or FormatException)
        {
            throw new BackendException(HttpStatusCode.Conflict, "client_package_invalid", error);
        }
    }
}
