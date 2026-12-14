// A pipe-only rapidgzip filter. Never opens image files or accepts command-line options.
#ifdef _WIN32
#define NOMINMAX
#define WIN32_LEAN_AND_MEAN
#include <windows.h>
#include <fcntl.h>
#include <io.h>
#else
#include <sys/resource.h>
#endif

#include <cstdio>
#include <memory>
#include <filereader/Standard.hpp>
#include <rapidgzip/ParallelGzipReader.hpp>

namespace {
constexpr size_t memoryLimit = 1280ULL << 20;

bool limitMemory()
{
#ifdef _WIN32
    if ( _setmode( _fileno( stdin ), _O_BINARY ) < 0 || _setmode( _fileno( stdout ), _O_BINARY ) < 0 ) {
        return false;
    }
    // Retain the nested job handle until process exit. The caller owns the outer cancellation job.
    const auto job = CreateJobObjectW( nullptr, nullptr );
    JOBOBJECT_EXTENDED_LIMIT_INFORMATION limits{};
    limits.BasicLimitInformation.LimitFlags = JOB_OBJECT_LIMIT_PROCESS_MEMORY;
    limits.ProcessMemoryLimit = memoryLimit;
    return job && SetInformationJobObject( job, JobObjectExtendedLimitInformation, &limits, sizeof( limits ) )
           && AssignProcessToJobObject( job, GetCurrentProcess() );
#else
    const rlimit limit{ memoryLimit, memoryLimit };
    return setrlimit( RLIMIT_AS, &limit ) == 0;
#endif
}
}

int main( int argc, char** )
{
    // The importer only hands over input after this process has installed the hard limit.
    if ( argc != 1 || !limitMemory() || std::fputs( "DLRG1\n", stdout ) < 0 || std::fflush( stdout ) ) {
        return 2;
    }
    try {
        auto input = std::make_unique<rapidgzip::StandardFileReader>( 0 );
        rapidgzip::ParallelGzipReader<> reader( std::move( input ), 6, 1024 * 1024 );
        reader.setCRC32Enabled( true );
        reader.setKeepIndex( false );
        auto buffer = std::make_unique<char[]>( 256 * 1024 );
        while ( const auto n = reader.read( buffer.get(), 256 * 1024 ) ) {
            if ( std::fwrite( buffer.get(), 1, n, stdout ) != n ) {
                return 3;
            }
        }
        return std::fflush( stdout ) == 0 ? 0 : 3;
    } catch ( ... ) {
        return 4;
    }
}
