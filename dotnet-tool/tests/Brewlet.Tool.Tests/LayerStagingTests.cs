namespace Brewlet.Tool.Tests;

public sealed class LayerStagingTests
{
    [Fact]
    public void Splits_package_assets_from_the_application_without_changing_bytes()
    {
        using var layout = new PublishLayout().ConsoleApp().File("App.dll", "app bytes");
        var output = Directory.CreateDirectory(Path.Combine(layout.Root, "out")).FullName;

        var layers = LayerStaging.Stage(PublishOutput.Read(layout.Directory, null), output);

        Assert.Equal(
            ["App.deps.json", "App.dll", "App.runtimeconfig.json", "Greeting.dll", "appsettings.json"],
            Files(layers.Application));
        Assert.NotNull(layers.Dependencies);
        Assert.Equal(
            ["Newtonsoft.Json.dll", "de/Newtonsoft.Json.resources.dll", "runtimes/linux-x64/native/libsample.so"],
            Files(layers.Dependencies));
        Assert.Equal("app bytes", File.ReadAllText(Path.Combine(layers.Application, "App.dll")));
    }

    [Fact]
    public void An_app_without_packages_has_one_layer_and_keeps_empty_directories()
    {
        using var layout = new PublishLayout()
            .RuntimeConfig("Web", "Microsoft.NETCore.App", "Microsoft.AspNetCore.App")
            .File("Web.dll").File("wwwroot/css/site.css");
        Directory.CreateDirectory(Path.Combine(layout.Directory, "wwwroot", "uploads"));
        var output = Directory.CreateDirectory(Path.Combine(layout.Root, "out")).FullName;

        var layers = LayerStaging.Stage(PublishOutput.Read(layout.Directory, null), output);

        Assert.Null(layers.Dependencies);
        Assert.True(Directory.Exists(Path.Combine(layers.Application, "wwwroot", "uploads")));
        Assert.Equal(["Web.dll", "Web.runtimeconfig.json", "wwwroot/css/site.css"], Files(layers.Application));
    }

    [Fact]
    public void Files_become_world_readable_and_directories_searchable_with_fixed_times()
    {
        Assert.SkipWhen(OperatingSystem.IsWindows(), "Unix modes");
        using var layout = new PublishLayout().ConsoleApp().File("App");
        File.SetUnixFileMode(Path.Combine(layout.Directory, "App.dll"), UnixFileMode.UserRead | UnixFileMode.UserWrite);
        File.SetUnixFileMode(
            Path.Combine(layout.Directory, "App"),
            UnixFileMode.UserRead | UnixFileMode.UserWrite | UnixFileMode.UserExecute);
        var output = Directory.CreateDirectory(Path.Combine(layout.Root, "out")).FullName;

        var layers = LayerStaging.Stage(PublishOutput.Read(layout.Directory, null), output);

        Assert.Equal("rw-r--r--", Mode(Path.Combine(layers.Application, "App.dll")));
        Assert.Equal("rwxr-xr-x", Mode(Path.Combine(layers.Application, "App")));
        Assert.Equal("rwxr-xr-x", Mode(Path.Combine(layers.Dependencies!, "runtimes", "linux-x64")));
        Assert.Equal(DateTime.UnixEpoch, Directory.GetLastWriteTimeUtc(layers.Application));
        Assert.Equal(DateTime.UnixEpoch, Directory.GetLastWriteTimeUtc(Path.Combine(layers.Dependencies!, "de")));
        Assert.Equal(
            File.GetLastWriteTimeUtc(Path.Combine(layout.Directory, "Greeting.dll")),
            File.GetLastWriteTimeUtc(Path.Combine(layers.Application, "Greeting.dll")));
    }

    [Theory]
    [InlineData(UnixFileMode.GroupExecute)]
    [InlineData(UnixFileMode.OtherExecute)]
    public void Any_execute_bit_keeps_a_file_executable(UnixFileMode execute)
    {
        Assert.SkipWhen(OperatingSystem.IsWindows(), "Unix modes");
        using var layout = new PublishLayout().ConsoleApp().File("helper");
        File.SetUnixFileMode(
            Path.Combine(layout.Directory, "helper"),
            UnixFileMode.UserRead | UnixFileMode.UserWrite | UnixFileMode.GroupRead | execute);
        var output = Directory.CreateDirectory(Path.Combine(layout.Root, "out")).FullName;

        var layers = LayerStaging.Stage(PublishOutput.Read(layout.Directory, null), output);

        Assert.Equal("rwxr-xr-x", Mode(Path.Combine(layers.Application, "helper")));
    }

    [Fact]
    public void Refuses_symbolic_links()
    {
        using var layout = new PublishLayout().ConsoleApp();
        File.CreateSymbolicLink(Path.Combine(layout.Directory, "linked.json"), "appsettings.json");
        var output = Directory.CreateDirectory(Path.Combine(layout.Root, "out")).FullName;

        var refused = Assert.Throws<ProducerException>(
            () => LayerStaging.Stage(PublishOutput.Read(layout.Directory, null), output));

        Assert.Contains("linked.json", refused.Message, StringComparison.Ordinal);
    }

    [Theory]
    [InlineData(".")]
    [InlineData("/root")]
    public void Refuses_a_directory_link_before_walking_into_it(string target)
    {
        using var layout = new PublishLayout().ConsoleApp();
        Directory.CreateSymbolicLink(Path.Combine(layout.Directory, "loop"), target == "." ? layout.Directory : target);
        var output = Directory.CreateDirectory(Path.Combine(layout.Root, "out")).FullName;

        var refused = Assert.Throws<ProducerException>(
            () => LayerStaging.Stage(PublishOutput.Read(layout.Directory, null), output));

        Assert.Equal("Symbolic links are not producer inputs: loop", refused.Message);
    }

    private static string[] Files(string root) =>
        Directory.EnumerateFiles(root, "*", SearchOption.AllDirectories)
            .Select(path => Path.GetRelativePath(root, path).Replace('\\', '/'))
            .Order(StringComparer.Ordinal)
            .ToArray();

    private static string Mode(string path)
    {
        var mode = File.GetUnixFileMode(path);
        char Bit(UnixFileMode flag, char set) => (mode & flag) != 0 ? set : '-';
        return string.Concat(
            Bit(UnixFileMode.UserRead, 'r'), Bit(UnixFileMode.UserWrite, 'w'), Bit(UnixFileMode.UserExecute, 'x'),
            Bit(UnixFileMode.GroupRead, 'r'), Bit(UnixFileMode.GroupWrite, 'w'), Bit(UnixFileMode.GroupExecute, 'x'),
            Bit(UnixFileMode.OtherRead, 'r'), Bit(UnixFileMode.OtherWrite, 'w'), Bit(UnixFileMode.OtherExecute, 'x'));
    }
}
