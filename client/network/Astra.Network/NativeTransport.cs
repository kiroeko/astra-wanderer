using System.Runtime.InteropServices;
using Microsoft.Win32.SafeHandles;

namespace Astra.Network;

internal sealed class NativeTransport : IDisposable
{
    internal const int MaxPacketBytes = 64 * 1024;
    private static readonly object LoadLock = new();
    private static string? _libraryPath;
    private static bool _acceptanceMacArm64;
    private static bool _bound;
    private readonly EndpointHandle _endpoint;
    private readonly uint _connection;
    private readonly byte[] _buffer = new byte[MaxPacketBytes];
    private ulong _sentReliableMessages, _sentReliableBytes;
    private ulong _sentUnreliableMessages, _sentUnreliableBytes;
    private ulong _receivedReliableMessages, _receivedReliableBytes;
    private ulong _receivedUnreliableMessages, _receivedUnreliableBytes;

    internal ApplicationTraffic ApplicationTraffic => new(
        _sentReliableMessages, _sentReliableBytes, _sentUnreliableMessages, _sentUnreliableBytes,
        _receivedReliableMessages, _receivedReliableBytes, _receivedUnreliableMessages, _receivedUnreliableBytes);

    private NativeTransport(EndpointHandle endpoint, uint connection)
    {
        _endpoint = endpoint;
        _connection = connection;
    }

    internal static void LoadLibrary(string path)
    {
        RequireWindowsX64();
        LoadExplicitLibrary(path, acceptanceMacArm64: false);
    }

    // The load fixture can use a temporary C ABI build on a second machine.
    // The regular GameClient entry point still supports Windows x64 only.
    internal static void LoadMacArm64ForAcceptance(string path)
    {
        if (!OperatingSystem.IsMacOS() || RuntimeInformation.ProcessArchitecture != Architecture.Arm64)
            throw new PlatformNotSupportedException("The acceptance bridge requires macOS ARM64.");
        LoadExplicitLibrary(path, acceptanceMacArm64: true);
    }

    private static void LoadExplicitLibrary(string path, bool acceptanceMacArm64)
    {
        var fullPath = Path.GetFullPath(path);
        lock (LoadLock)
        {
            var pathComparison = acceptanceMacArm64 ? StringComparison.Ordinal : StringComparison.OrdinalIgnoreCase;
            if (string.Equals(fullPath, _libraryPath, pathComparison))
                return;
            if (_bound || _libraryPath is not null)
                throw new InvalidOperationException("Astra native library is already configured.");
            var handle = NativeLibrary.Load(fullPath);
            try
            {
                NativeLibrary.SetDllImportResolver(typeof(NativeTransport).Assembly,
                    (name, _, _) => name == Imports.Library ? handle : IntPtr.Zero);
                _libraryPath = fullPath;
                _acceptanceMacArm64 = acceptanceMacArm64;
            }
            catch
            {
                NativeLibrary.Free(handle);
                throw;
            }
        }
    }

    internal static NativeTransport Connect(string address, bool allowDirectIp, string? expectedHost)
    {
        Bind();
        var status = expectedHost is null
            ? Imports.Connect(address, allowDirectIp ? 1 : 0, out var endpoint, out var connection)
            : Imports.ConnectAuthenticated(address, expectedHost, out endpoint, out connection);
        if (status != 1)
        {
            endpoint.Dispose();
            throw new IOException($"Astra UDP connect returned {status}.");
        }
        return new NativeTransport(endpoint, connection);
    }

    private static void Bind()
    {
        lock (LoadLock)
        {
            if (!_acceptanceMacArm64)
                RequireWindowsX64();
            if (Imports.AbiVersion() != 1)
                throw new InvalidOperationException("Astra native ABI v1 is required.");
            _bound = true;
        }
    }

    internal static byte[] RequestCertificate()
    {
        Bind();
        var bytes = new byte[4096];
        if (Imports.CertificateRequest(bytes, (uint)bytes.Length, out var size) != 1 || size == 0 || size > bytes.Length)
            throw new IOException("The native socket did not generate a certificate request.");
        return bytes[..(int)size];
    }

    internal static void InstallCertificate(string authority, byte[] certificate)
    {
        if (string.IsNullOrEmpty(authority) || authority.Contains('\0') || certificate is not { Length: > 0 and <= 4096 } ||
            Imports.InstallCertificate(authority, certificate, (uint)certificate.Length) != 1)
            throw new IOException("The native socket rejected the UDP certificate.");
    }

    internal static void ResetUdpCredentials()
    {
        Bind();
        if (Imports.ClearCredentials() != 1)
            throw new IOException("Close active native endpoints before resetting UDP credentials.");
    }

    private static void RequireWindowsX64()
    {
        if (!OperatingSystem.IsWindows() || RuntimeInformation.ProcessArchitecture != Architecture.X64)
            throw new PlatformNotSupportedException("Astra UDP v1 requires Windows x64.");
    }

    internal static void Pump() => Imports.Pump();

    internal bool Read(out TransportEvent item, out ReadOnlySpan<byte> payload)
    {
        var status = Imports.Read(_endpoint, out item, _buffer, (uint)_buffer.Length);
        if (status < 0)
            throw new IOException($"Astra UDP read returned {status}.");
        payload = _buffer.AsSpan(0, checked((int)item.Length));
        if (status == 1 && item.Kind == 3)
        {
            if (item.MessageIsUnreliable)
            {
                _receivedUnreliableMessages++;
                _receivedUnreliableBytes += item.Length;
            }
            else
            {
                _receivedReliableMessages++;
                _receivedReliableBytes += item.Length;
            }
        }
        return status == 1;
    }

    internal bool Send(byte[] payload, bool reliable)
    {
        var status = Imports.Send(_endpoint, _connection, payload, (uint)payload.Length, reliable ? 1 : 0);
        if (status < 0)
            throw new IOException($"Astra UDP send returned {status}.");
        if (status != 1)
            return false;
        if (reliable)
        {
            _sentReliableMessages++;
            _sentReliableBytes += (uint)payload.Length;
        }
        else
        {
            _sentUnreliableMessages++;
            _sentUnreliableBytes += (uint)payload.Length;
        }
        return true;
    }

    public void Dispose() => _endpoint.Dispose();


    internal static Position StepMove(ActorState actor, MoveDirection input)
    {
        Imports.StepMove(actor.Position.X, actor.Position.Z, input.X, input.Z, actor.MoveUnitsPerTick,
            out var x, out var z);
        return new Position(x, z);
    }

    internal static Func<ActorState, MoveDirection, Position> MapMovement(BackendMap map)
    {
        var bounds = new NativeMapRect(map.Bounds);
        var collision = new MapCollisionIndex(map);
        return (actor, direction) =>
        {
            var blockers = collision.BlockersFor(actor, direction, out var blockerCount);
            if (Imports.StepMapMove(actor.Position.X, actor.Position.Z, direction.X, direction.Z,
                    actor.MoveUnitsPerTick, in bounds, blockers, blockerCount, out var x, out var z) != 0)
                throw new InvalidDataException("The shared simulation rejected the room's collision map.");
            return new Position(x, z);
        };
    }

    internal sealed class MapCollisionIndex
    {
        private const int MaxTileReferences = 1 << 20;
        private readonly int _cellSize;
        private readonly BackendMapRect _bounds;
        private readonly NativeMapRect[] _blockers;
        private readonly int[] _columnCoordinates;
        private readonly Column[] _columns;
        private readonly bool[] _marked;
        private readonly List<int> _candidateIds = [];
        private NativeMapRect[] _candidates = [];
        private (int MinX, int MaxX, int MinZ, int MaxZ)? _lastQuery;

        internal MapCollisionIndex(BackendMap map)
        {
            _bounds = map.Bounds;
            _cellSize = map.CellSize;
            if (_cellSize <= 0 || !Valid(_bounds))
                throw new InvalidDataException("The room must provide valid map bounds and a positive collision cell size.");

            var authored = map.Blockers ?? [];
            _blockers = new NativeMapRect[authored.Length];
            _marked = new bool[authored.Length];
            var coordinates = new Dictionary<int, Dictionary<int, List<int>>>();
            long remainingReferences = MaxTileReferences;
            for (var i = 0; i < authored.Length; i++)
            {
                var rect = authored[i];
                if (!Valid(rect) || rect.Min.X < _bounds.Min.X || rect.Max.X > _bounds.Max.X ||
                    rect.Min.Z < _bounds.Min.Z || rect.Max.Z > _bounds.Max.Z)
                    throw new InvalidDataException("A map collision block lies outside its bounds.");
                _blockers[i] = new NativeMapRect(rect);
                var firstX = Cell(rect.Min.X);
                var lastX = Cell(rect.Max.X);
                var firstZ = Cell(rect.Min.Z);
                var lastZ = Cell(rect.Max.Z);
                var width = (long)lastX - firstX + 1;
                var depth = (long)lastZ - firstZ + 1;
                if (depth > remainingReferences / width)
                    throw new InvalidDataException("The room exceeded the map collision index budget.");
                remainingReferences -= width * depth;
                for (long x = firstX; x <= lastX; x++)
                {
                    if (!coordinates.TryGetValue((int)x, out var rows))
                        coordinates.Add((int)x, rows = []);
                    for (long z = firstZ; z <= lastZ; z++)
                    {
                        if (!rows.TryGetValue((int)z, out var indexes))
                            rows.Add((int)z, indexes = []);
                        indexes.Add(i);
                    }
                }
            }
            _columnCoordinates = coordinates.Keys.Order().ToArray();
            _columns = new Column[_columnCoordinates.Length];
            for (var i = 0; i < _columns.Length; i++)
            {
                var rows = coordinates[_columnCoordinates[i]];
                var z = rows.Keys.Order().ToArray();
                _columns[i] = new Column(z, z.Select(coordinate => rows[coordinate].ToArray()).ToArray());
            }
        }

        // GameClient drives and replays predictions on its serial update loop.
        // The candidate prefix can be reused until the swept cell envelope changes.
        internal NativeMapRect[] BlockersFor(ActorState actor, MoveDirection direction, out uint count)
        {
            var start = actor.Position;
            var speed = (long)Math.Max(0, actor.MoveUnitsPerTick);
            // The native diagonal step may travel less on each axis.
            var endX = (int)Math.Clamp(start.X + Math.Sign(direction.X) * speed, _bounds.Min.X, _bounds.Max.X);
            var endZ = (int)Math.Clamp(start.Z + Math.Sign(direction.Z) * speed, _bounds.Min.Z, _bounds.Max.Z);
            var query = (MinX: Cell(Math.Min(start.X, endX)), MaxX: Cell(Math.Max(start.X, endX)),
                         MinZ: Cell(Math.Min(start.Z, endZ)), MaxZ: Cell(Math.Max(start.Z, endZ)));
            if (_lastQuery != query)
            {
                _candidateIds.Clear();
                for (var x = LowerBound(_columnCoordinates, query.MinX);
                     x < _columns.Length && _columnCoordinates[x] <= query.MaxX; x++)
                {
                    var column = _columns[x];
                    for (var z = LowerBound(column.Coordinates, query.MinZ);
                         z < column.Coordinates.Length && column.Coordinates[z] <= query.MaxZ; z++)
                    {
                        foreach (var id in column.Blockers[z])
                        {
                            if (!_marked[id])
                            {
                                _candidateIds.Add(id);
                                _marked[id] = true;
                            }
                        }
                    }
                }
                // Preserve native clipping order even when a blocker spans several cells.
                _candidateIds.Sort();
                if (_candidates.Length < _candidateIds.Count)
                    Array.Resize(ref _candidates, Math.Min(_blockers.Length, Math.Max(_candidateIds.Count, 2 * _candidates.Length)));
                for (var i = 0; i < _candidateIds.Count; i++)
                {
                    var id = _candidateIds[i];
                    _marked[id] = false;
                    _candidates[i] = _blockers[id];
                }
                _lastQuery = query;
            }
            count = (uint)_candidateIds.Count;
            return _candidates;
        }

        private static int LowerBound(int[] values, int value)
        {
            var i = Array.BinarySearch(values, value);
            return i < 0 ? ~i : i;
        }

        private int Cell(int coordinate) => coordinate / _cellSize - (coordinate % _cellSize < 0 ? 1 : 0);

        private static bool Valid(BackendMapRect? rect) =>
            rect is not null && rect.Min.X < rect.Max.X && rect.Min.Z < rect.Max.Z;

        private readonly record struct Column(int[] Coordinates, int[][] Blockers);
    }

    [StructLayout(LayoutKind.Sequential)]
    internal readonly struct NativeMapRect(BackendMapRect rect)
    {
        private readonly int _minX = rect.Min.X;
        private readonly int _minZ = rect.Min.Z;
        private readonly int _maxX = rect.Max.X;
        private readonly int _maxZ = rect.Max.Z;
    }

    internal static void SetTestConditions(uint lagMs, uint jitterMs, uint lossBasisPoints)
    {
        var status = Imports.SetTestConditions(lagMs, jitterMs, lossBasisPoints);
        if (status != 1)
            throw new IOException($"Astra UDP test conditions returned {status}.");
    }

    [StructLayout(LayoutKind.Sequential)]
    internal struct TransportEvent
    {
        internal uint Kind;
        internal uint Connection;
        internal uint Length;
        internal int Reason;

        // For message events the bridge uses Reason for the delivery flag.
        internal readonly bool MessageIsUnreliable => Kind == 3 && Reason == 1;
    }

    private sealed class EndpointHandle : SafeHandleZeroOrMinusOneIsInvalid
    {
        public EndpointHandle() : base(ownsHandle: true) { }

        protected override bool ReleaseHandle()
        {
            Imports.Destroy(handle);
            return true;
        }
    }

    private static class Imports
    {
        internal const string Library = "astra_native";
        private const CallingConvention Cdecl = CallingConvention.Cdecl;

        [DllImport(Library, EntryPoint = "astra_net_abi_version", CallingConvention = Cdecl, ExactSpelling = true)]
        internal static extern uint AbiVersion();

        [DllImport(Library, EntryPoint = "astra_step_move", CallingConvention = Cdecl, ExactSpelling = true)]
        internal static extern void StepMove(int x, int z, int dx, int dz, int speed, out int nextX, out int nextZ);

        [DllImport(Library, EntryPoint = "astra_step_map_move", CallingConvention = Cdecl, ExactSpelling = true)]
        internal static extern int StepMapMove(int x, int z, int dx, int dz, int speed, in NativeMapRect bounds,
            [In] NativeMapRect[] blockers, uint blockerCount, out int nextX, out int nextZ);

        [DllImport(Library, EntryPoint = "astra_net_connect", CallingConvention = Cdecl, ExactSpelling = true)]
        internal static extern int Connect([MarshalAs(UnmanagedType.LPUTF8Str)] string address, int directIp,
            out EndpointHandle endpoint, out uint connection);

        [DllImport(Library, EntryPoint = "astra_net_connect_authenticated", CallingConvention = Cdecl, ExactSpelling = true)]
        internal static extern int ConnectAuthenticated([MarshalAs(UnmanagedType.LPUTF8Str)] string address,
            [MarshalAs(UnmanagedType.LPUTF8Str)] string expectedHost, out EndpointHandle endpoint, out uint connection);

        [DllImport(Library, EntryPoint = "astra_net_certificate_request", CallingConvention = Cdecl, ExactSpelling = true)]
        internal static extern int CertificateRequest([Out] byte[] bytes, uint capacity, out uint size);

        [DllImport(Library, EntryPoint = "astra_net_set_certificate", CallingConvention = Cdecl, ExactSpelling = true)]
        internal static extern int InstallCertificate([MarshalAs(UnmanagedType.LPUTF8Str)] string authority, byte[] certificate, uint size);

        [DllImport(Library, EntryPoint = "astra_net_clear_credentials", CallingConvention = Cdecl, ExactSpelling = true)]
        internal static extern int ClearCredentials();

        [DllImport(Library, EntryPoint = "astra_net_destroy", CallingConvention = Cdecl, ExactSpelling = true)]
        internal static extern void Destroy(IntPtr endpoint);

        [DllImport(Library, EntryPoint = "astra_net_pump", CallingConvention = Cdecl, ExactSpelling = true)]
        internal static extern void Pump();

        [DllImport(Library, EntryPoint = "astra_net_read", CallingConvention = Cdecl, ExactSpelling = true)]
        internal static extern int Read(EndpointHandle endpoint, out TransportEvent item, [Out] byte[] data, uint capacity);

        [DllImport(Library, EntryPoint = "astra_net_send", CallingConvention = Cdecl, ExactSpelling = true)]
        internal static extern int Send(EndpointHandle endpoint, uint connection, byte[] data, uint length, int reliable);

        [DllImport(Library, EntryPoint = "astra_net_test_conditions", CallingConvention = Cdecl, ExactSpelling = true)]
        internal static extern int SetTestConditions(uint lagMs, uint jitterMs, uint lossBasisPoints);
    }
}
