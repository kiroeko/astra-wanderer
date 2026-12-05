using System.Runtime.InteropServices;
using Microsoft.Win32.SafeHandles;

namespace Astra.Network;

[StructLayout(LayoutKind.Sequential)]
public readonly record struct ScenePoint(int X, int Y, int Z);

[StructLayout(LayoutKind.Sequential)]
public readonly record struct SceneBox(ScenePoint Min, ScenePoint Max)
{
    public bool ContainsArea(ScenePoint p) => p.X >= Min.X && p.X < Max.X && p.Y >= Min.Y && p.Y < Max.Y && p.Z >= Min.Z && p.Z < Max.Z;
}

public sealed record BackendSceneReach(int Horizontal, int Below, int Above);
public sealed record BackendTerrainPolicy(string OverviewScene, BackendSceneReach Detail, BackendSceneReach Proxy,
    uint LookaheadMs, uint RetainMs, int FogStart, int FogEnd);
public sealed record BackendSceneChunk(string Id, SceneBox Bounds, string? Area = null, string? ProxyScene = null);
public sealed record BackendSceneArea(string Id, SceneBox Bounds);
public sealed record BackendScenePrefetch(string Id, SceneBox Trigger, string[] Targets, string? FromArea = null);
public sealed record BackendSceneIndex(string Revision, BackendTerrainPolicy Terrain, BackendSceneChunk[] Chunks,
    BackendSceneArea[] Areas, BackendScenePrefetch[] PrefetchLinks);
public sealed record BackendSpatialBody(int Radius, int Height);
public sealed record BackendSpatialVault(SceneBox Volume, ScenePoint Key, ScenePoint Chest);
public sealed record BackendSpatialMap(string Scenes, SceneBox Bounds, ScenePoint Camp, BackendSpatialBody Body,
    uint PrimaryAttack, BackendSpatialVault[]? Vaults, uint[]? ChargeActions = null);

/// <summary>Indexed scene bounds. Each query borrows a result buffer until the next query.</summary>
public sealed class SpatialOctree : IDisposable
{
    private readonly OctreeHandle _handle;
    private uint[] _matches = new uint[16];

    public SpatialOctree(SceneBox bounds, IReadOnlyList<SceneBox> boxes)
    {
        var entries = new Entry[boxes.Count];
        for (var i = 0; i < entries.Length; i++)
            entries[i] = new(boxes[i], (uint)i);
        _handle = Native.Create(in bounds, entries, (uint)entries.Length);
        if (_handle.IsInvalid)
            throw new InvalidDataException("Invalid spatial partition bounds.");
    }

    public ReadOnlySpan<uint> Query(SceneBox bounds)
    {
        var size = QueryInto(bounds);
        if (size > _matches.Length)
        {
            Array.Resize(ref _matches, size);
            size = QueryInto(bounds);
        }
        return _matches.AsSpan(0, size);
    }

    private int QueryInto(SceneBox bounds) => checked((int)Native.Query(_handle, in bounds, _matches, (uint)_matches.Length));

    public void Dispose() => _handle.Dispose();

    [StructLayout(LayoutKind.Sequential)]
    private readonly record struct Entry(SceneBox Bounds, uint Id);

    private sealed class OctreeHandle : SafeHandleZeroOrMinusOneIsInvalid
    {
        private OctreeHandle() : base(ownsHandle: true) { }

        protected override bool ReleaseHandle()
        {
            Native.Destroy(handle);
            return true;
        }
    }

    private static class Native
    {
        private const string Library = "astra_native";
        [DllImport(Library, EntryPoint = "astra_octree_create", CallingConvention = CallingConvention.Cdecl, ExactSpelling = true)]
        internal static extern OctreeHandle Create(in SceneBox bounds, [In] Entry[] entries, uint count);

        [DllImport(Library, EntryPoint = "astra_octree_query", CallingConvention = CallingConvention.Cdecl, ExactSpelling = true)]
        internal static extern uint Query(OctreeHandle tree, in SceneBox bounds, [Out] uint[] ids, uint capacity);

        [DllImport(Library, EntryPoint = "astra_octree_destroy", CallingConvention = CallingConvention.Cdecl, ExactSpelling = true)]
        internal static extern void Destroy(IntPtr tree);
    }
}
